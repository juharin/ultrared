// Package agent is the "brain": the loop that calls the model, runs the tools it
// asks for through an executor, and feeds the results back.
//
// The loop never talks to a user directly. It reports everything as
// session.Events through Emit, and when a tool needs approval it emits an
// approval_requested event and waits until some client calls Resolve. That
// keeps it usable from any client: the CLI now, a server and apps later.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/juharin/ultrared/internal/executor"
	"github.com/juharin/ultrared/internal/permission"
	"github.com/juharin/ultrared/internal/session"
	"github.com/juharin/ultrared/internal/tools"
)

type Agent struct {
	Client    *anthropic.Client
	Model     anthropic.Model
	Exec      executor.Executor
	Tools     []tools.Definition
	MaxTurns  int
	SessionID string // stamped on every event

	// Environment tells the model where its tools run: the sandbox, whether
	// it has network, what is installed. It goes into the system prompt, so
	// it must not change during a session, or the prompt cache misses.
	Environment string

	// Emit receives every event, in order, on the goroutine running Send.
	// It may call Resolve or ResolveAlways. nil drops events.
	Emit func(session.Event)
	// Permit decides, before a tool call runs, whether it runs (Allow), must
	// be approved by a client first (Ask), or is refused (Deny); the reason
	// goes into approval_requested, or into the error result of a refused
	// call. nil allows everything. permission.Policy.Decide is one.
	Permit func(tool string, input json.RawMessage) permission.Decision
	// Grant adds allow rules for the rest of the session, when a client
	// answers "always allow" and when Restore finds rules an earlier answer
	// added. permission.Policy.Allow, called once per rule, is one.
	Grant func(rules []string) error

	mu      sync.Mutex
	seq     int64
	step    int64                       // model responses so far; only Send and Restore touch it
	pending map[string]*pendingApproval // tool_use_id -> request, while waiting for approval

	conversation []anthropic.MessageParam
}

const systemPrompt = `You are a coding agent working in a repository at the workspace root.
Inspect before you edit (read_file, bash with ls/rg). Create files with write_file and make
small, exact edits with edit_file, not with bash (heredocs, redirects, sed -i): the user
allows tool calls by rules on the tool and the path, and those rules can't see what a bash
command writes, so such a command waits for the user to approve it every time.
Each bash call starts in the workspace root. Where a command takes a path, give it one
(ls kanban/src, go test ./kanban/...) instead of starting with cd, which rules allow only
for the exact directory.
Verify your work by running the project's tests or build. When finished, reply with a short
summary and no tool calls.`

// Send runs one user turn: it calls the model, executes tools, feeds results
// back, and repeats until the model answers without tool calls.
// Your original Run() did one inference per user message and dropped
// tool_use blocks, so tools never ran. This inner loop is the missing piece.
// The turn always ends with a turn_done event, carrying the error if any.
func (a *Agent) Send(ctx context.Context, userText string) (err error) {
	a.emit(session.Event{Type: session.UserMessage, Text: userText})
	defer func() {
		done := session.Event{Type: session.TurnDone}
		if err != nil {
			done.Error = err.Error()
		}
		a.emit(done)
	}()

	a.conversation = append(a.conversation,
		anthropic.NewUserMessage(anthropic.NewTextBlock(userText)))

	for turn := 0; turn < a.MaxTurns; turn++ {
		msg, err := a.infer(ctx, a.step+1)
		if err != nil {
			return err
		}
		a.step++
		step := a.step
		a.conversation = append(a.conversation, msg.ToParam())
		a.emit(session.Event{Type: session.ModelResponse, Step: step, StopReason: string(msg.StopReason), Usage: &session.Usage{
			InputTokens:              msg.Usage.InputTokens,
			CacheReadInputTokens:     msg.Usage.CacheReadInputTokens,
			CacheCreationInputTokens: msg.Usage.CacheCreationInputTokens,
			OutputTokens:             msg.Usage.OutputTokens,
		}})

		var results []anthropic.ContentBlockParamUnion
		for _, block := range msg.Content {
			switch b := block.AsAny().(type) {
			case anthropic.TextBlock:
				a.emit(session.Event{Type: session.AssistantText, Step: step, Text: b.Text})
			case anthropic.ToolUseBlock:
				a.emit(session.Event{Type: session.ToolCall, Step: step, ToolUseID: b.ID, Tool: b.Name, Input: b.Input})
				out, isErr := a.runTool(ctx, step, b.ID, b.Name, b.Input)
				a.emit(session.Event{Type: session.ToolResult, Step: step, ToolUseID: b.ID, Tool: b.Name, Output: out, IsError: isErr})
				results = append(results, anthropic.NewToolResultBlock(b.ID, out, isErr))
			}
		}
		if len(results) == 0 { // stop rule: model is done
			return nil
		}
		a.conversation = append(a.conversation, anthropic.NewUserMessage(results...))
	}
	return fmt.Errorf("stopped after %d turns", a.MaxTurns)
}

func (a *Agent) runTool(ctx context.Context, step int64, id, name string, input json.RawMessage) (string, bool) {
	for _, t := range a.Tools {
		if t.Name != name {
			continue
		}
		d := permission.Decision{Action: permission.Allow}
		if a.Permit != nil {
			d = a.Permit(name, input)
		}
		switch d.Action {
		case permission.Allow:
		case permission.Ask:
			if ok, why := a.awaitApproval(ctx, step, id, name, input, d); !ok {
				return why, true
			}
		default:
			return "ERROR: not allowed to run this (" + d.Reason + ")", true
		}
		out, err := t.Function(ctx, a.Exec, input)
		if err != nil {
			return "ERROR: " + err.Error(), true
		}
		return out, false
	}
	return "ERROR: unknown tool " + name, true
}

// pendingApproval is a request waiting for a client's answer.
type pendingApproval struct {
	rules  []string    // what "always allow" would add
	answer chan answer // buffered: answering never blocks, even from inside Emit
}

type answer struct {
	allow, always bool
}

// awaitApproval emits approval_requested and blocks until a client calls
// Resolve or ResolveAlways, or the turn is cancelled. It reports whether the
// tool may run and, if not, why.
func (a *Agent) awaitApproval(ctx context.Context, step int64, id, name string, input json.RawMessage, d permission.Decision) (bool, string) {
	req := &pendingApproval{rules: d.Suggest, answer: make(chan answer, 1)}
	a.mu.Lock()
	if a.pending == nil {
		a.pending = make(map[string]*pendingApproval)
	}
	a.pending[id] = req
	a.mu.Unlock()

	a.emit(session.Event{Type: session.ApprovalRequested, Step: step, ToolUseID: id, Tool: name, Input: input, Reason: d.Reason, Rules: d.Suggest})

	var ans answer
	why := "denied by user"
	select {
	case ans = <-req.answer:
	case <-ctx.Done():
		a.mu.Lock()
		delete(a.pending, id)
		a.mu.Unlock()
		why = "interrupted while waiting for approval"
	}
	var granted []string
	if ans.always && a.Grant != nil {
		// If the rules can't be added, the call is still approved, once.
		if err := a.Grant(req.rules); err == nil {
			granted = req.rules
		}
	}
	a.emit(session.Event{Type: session.ApprovalResolved, Step: step, ToolUseID: id, Approved: &ans.allow, Rules: granted})
	return ans.allow, why
}

// Resolve answers a pending approval request. Any client may call it, from
// any goroutine, including from inside Emit. The first answer wins; it is an
// error if nothing is waiting for that tool_use_id.
func (a *Agent) Resolve(toolUseID string, allow bool) error {
	return a.answer(toolUseID, answer{allow: allow})
}

// ResolveAlways approves a pending request and adds the rules its
// approval_requested event offered, through Grant, so that calls they
// match run without asking for the rest of the session. It is an error if
// the request offered no rules; it then still waits for an answer.
func (a *Agent) ResolveAlways(toolUseID string) error {
	return a.answer(toolUseID, answer{allow: true, always: true})
}

func (a *Agent) answer(toolUseID string, ans answer) error {
	a.mu.Lock()
	req, ok := a.pending[toolUseID]
	switch {
	case !ok:
		a.mu.Unlock()
		return fmt.Errorf("no pending approval for %s", toolUseID)
	case ans.always && len(req.rules) == 0:
		a.mu.Unlock()
		return fmt.Errorf("approval %s offers no rules to always allow", toolUseID)
	case ans.always && a.Grant == nil:
		a.mu.Unlock()
		return errors.New("always allow: the agent has no Grant")
	}
	delete(a.pending, toolUseID)
	a.mu.Unlock()
	req.answer <- ans
	return nil
}

// emit numbers and stamps an event and hands it to Emit. The lock is not held
// while Emit runs, so Emit may call Resolve.
func (a *Agent) emit(e session.Event) {
	a.mu.Lock()
	a.seq++
	e.Seq = a.seq
	a.mu.Unlock()
	e.Session = a.SessionID
	e.Time = time.Now().UTC()
	if a.Emit != nil {
		a.Emit(e)
	}
}

// preview stamps an ephemeral event (see session.Type.Ephemeral) and hands it
// to Emit. It takes no seq: seq numbers only the events a session keeps.
func (a *Agent) preview(e session.Event) {
	e.Session = a.SessionID
	e.Time = time.Now().UTC()
	if a.Emit != nil {
		a.Emit(e)
	}
}

// infer streams the model's next response, emitting text_delta events for
// step as text arrives, and returns the complete response. A stream that ends
// before message_stop is an error, so a half-received response is never used.
func (a *Agent) infer(ctx context.Context, step int64) (*anthropic.Message, error) {
	stream := a.Client.Messages.NewStreaming(ctx, a.request(ctx))
	defer stream.Close()

	var msg anthropic.Message
	complete := false
	textBlocks := 0
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return nil, fmt.Errorf("response stream: %w", err)
		}
		switch ev.Type {
		case "content_block_start":
			if ev.ContentBlock.Type == "text" {
				textBlocks++
			}
		case "content_block_delta":
			if ev.Delta.Type != "text_delta" || ev.Delta.Text == "" {
				continue
			}
			text := ev.Delta.Text
			if textBlocks > 1 && msg.Content[ev.Index].Text == text { // first piece of a later text block
				text = "\n\n" + text
			}
			a.preview(session.Event{Type: session.TextDelta, Step: step, Text: text})
		case "message_stop":
			complete = true
		}
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	if !complete {
		return nil, fmt.Errorf("the response stream ended before the response was complete")
	}
	return &msg, nil
}

func (a *Agent) request(ctx context.Context) anthropic.MessageNewParams {
	params := make([]anthropic.ToolUnionParam, 0, len(a.Tools))
	for _, t := range a.Tools {
		params = append(params, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: t.InputSchema,
		}})
	}
	return anthropic.MessageNewParams{
		Model:     a.Model,
		MaxTokens: 16_000, // 1024 is too small: long edits get cut off mid tool call
		System:    []anthropic.TextBlockParam{{Text: systemPrompt + a.environment() + loadAgentsMD(ctx, a.Exec)}},
		Messages:  a.conversation,
		Tools:     params,
		// Cache the whole request: the marker goes on its last block, so the
		// next step reads tools, system prompt and history up to here from
		// the cache. The prefix must stay byte-identical for that, so nothing
		// in the tools or system prompt may change between requests.
		CacheControl: anthropic.NewCacheControlEphemeralParam(),
	}
}

func (a *Agent) environment() string {
	if a.Environment == "" {
		return ""
	}
	return "\n\n<environment>\n" + a.Environment + "\n</environment>"
}

func loadAgentsMD(ctx context.Context, ex executor.Executor) string {
	b, err := ex.ReadFile(ctx, "AGENTS.md")
	if err != nil || len(b) == 0 {
		return ""
	}
	return "\n\n<project_context file=\"AGENTS.md\">\n" + string(b) + "\n</project_context>"
}
