// A minimal coding-agent harness in Go, grown from your original main.go.
//
//	go run ./cmd/ultrared -dir ./myrepo                             # tools run on the host (no isolation!)
//	go run ./cmd/ultrared -dir ./myrepo -docker ultrared-sandbox    # tools run in a locked-down container
//	go run ./cmd/ultrared -dir ./myrepo -docker ultrared-sandbox -runtime runsc   # + gVisor
//	go run ./cmd/ultrared -dir ./myrepo -sessions .tmp/sessions    # keep the session log in .tmp/sessions/<id>.jsonl
//	go run ./cmd/ultrared -dir ./myrepo -sessions .tmp/sessions -resume <id>   # continue that session
//
// Day to day, `task run` does this for you (see Taskfile.yml).
//
// Needs ANTHROPIC_API_KEY. ANTHROPIC_BASE_URL is honoured too.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/juharin/ultrared/internal/agent"
	"github.com/juharin/ultrared/internal/executor"
	"github.com/juharin/ultrared/internal/session"
	"github.com/juharin/ultrared/internal/tools"
)

func main() {
	dir := flag.String("dir", ".", "workspace directory")
	image := flag.String("docker", "", "run tools in a container from this image (empty = run on host)")
	runtime := flag.String("runtime", "", "container runtime, e.g. runsc for gVisor")
	network := flag.Bool("net", false, "give the container network access")
	yolo := flag.Bool("yolo", false, "run tool calls without asking, unless a deny rule refuses them; with deny rules, bash commands that rules don't match still ask")
	permFile := flag.String("permissions", "", "permission rules file (default: <user config dir>/ultrared/permissions.json, if it exists)")
	model := flag.String("model", string(agent.DefaultModel), "model id")
	sessionsDir := flag.String("sessions", "", "keep each session's event log in this directory, as <id>.jsonl")
	resume := flag.String("resume", "", "continue the session with this id (needs -sessions)")
	flag.Parse()

	ctx := context.Background()
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	client := anthropic.NewClient()
	ag := &agent.Agent{
		Client: &client, Model: anthropic.Model(*model),
		Tools: tools.All(), MaxTurns: 60, SessionID: newSessionID(),
	}

	// Permission rules, read before anything is set up, so a bad rules file
	// can't leak a container.
	configDir, err := os.UserConfigDir()
	if err != nil {
		fail(err)
	}
	var toolNames []string
	for _, t := range ag.Tools {
		toolNames = append(toolNames, t.Name)
	}
	policy, rulesDesc, err := loadPolicy(*permFile, configDir, *dir, toolNames)
	if err != nil {
		fail(err)
	}
	policy.Yolo = *yolo
	ag.Permit = policy.Decide
	// "Always allow" adds rules to the policy for this session only; the
	// rules file is left alone. The session log keeps them for -resume.
	ag.Grant = func(rules []string) error {
		for _, r := range rules {
			if err := policy.Allow(r); err != nil {
				return err
			}
		}
		return nil
	}

	// The event log: one JSON event per line, the same events any client sees.
	// Set up, and a resumed session restored, before the container starts, so
	// that a bad path or a broken log can't leak a container.
	var eventLog *json.Encoder
	if *resume != "" && *sessionsDir == "" {
		fail(fmt.Errorf("-resume needs -sessions DIR, the directory that holds the session logs"))
	}
	if *sessionsDir != "" {
		if *resume != "" {
			ag.SessionID = *resume
		}
		f, events, err := openSessionLog(*sessionsDir, ag.SessionID, *resume != "")
		if err != nil {
			fail(err)
		}
		defer f.Close()
		eventLog = json.NewEncoder(f)
		if *resume != "" {
			if err := ag.Restore(events); err != nil {
				fail(err)
			}
			fmt.Printf("Resumed session %s: %s\n", ag.SessionID, recap(events))
			if rules := sessionRules(events); len(rules) > 0 {
				fmt.Println("session rules (always allowed):", strings.Join(rules, ", "))
			}
		}
	}

	var ex executor.Executor = &executor.Local{Root: *dir}
	if *image != "" {
		d, err := executor.NewDocker(ctx, *image, *dir, *runtime, *network)
		if err != nil {
			fail(err)
		}
		defer d.Close()
		ex = d
		fmt.Printf("sandbox container %s (network=%v)\n", d.ID[:12], *network)
	} else {
		fmt.Println("WARNING: tools run directly on this machine. Use -docker for isolation.")
	}
	fmt.Println("permission rules:", rulesDesc)
	if *yolo {
		fmt.Println("-yolo: tool calls run without asking, unless a deny rule refuses them (with deny rules, bash commands no rule matches still ask)")
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	readLine := func() (string, bool) {
		if !scanner.Scan() {
			return "", false
		}
		return scanner.Text(), true
	}

	ag.Exec = ex
	// Path rules also check where a path really leads, in the executor's
	// filesystem, so a symlink can't carry an allowed path elsewhere.
	policy.Resolve = func(p string) (string, error) { return ex.Resolve(ctx, p) }
	ag.Environment = describeEnvironment(ctx, ex, *image != "", *network)

	// The CLI is a client of the agent's event stream: it logs the session's
	// events (not the ephemeral text_delta previews) and renders them,
	// answers approval requests from the keyboard, and adds up each turn's
	// token usage.
	var turnTokens tokenTally
	cutOff := false // a reply this turn hit max_tokens
	out := &screen{w: os.Stdout}
	ag.Emit = func(e session.Event) {
		if eventLog != nil && !e.Type.Ephemeral() {
			if err := eventLog.Encode(e); err != nil {
				fmt.Fprintln(os.Stderr, "event log:", err)
			}
		}
		out.render(e)
		switch e.Type {
		case session.ModelResponse:
			turnTokens.add(e.Usage)
			cutOff = cutOff || e.StopReason == "max_tokens"
		case session.TurnDone:
			if cutOff {
				fmt.Println("\033[31m  (a reply hit max_tokens and was cut off)\033[0m")
			}
			if line := turnTokens.String(); line != "" {
				fmt.Printf("\033[90m  %s\033[0m\n", line)
			}
			turnTokens, cutOff = tokenTally{}, false
		}
		if e.Type == session.ApprovalRequested {
			approvalPrompt(os.Stdout, e)
			ans, _ := readLine()
			switch ans = strings.TrimSpace(strings.ToLower(ans)); {
			case ans == "a" && len(e.Rules) > 0:
				if err := ag.ResolveAlways(e.ToolUseID); err != nil {
					fmt.Println("  always allow failed, allowing once:", err)
					ag.Resolve(e.ToolUseID, true)
				}
			default:
				ag.Resolve(e.ToolUseID, ans == "y")
			}
		}
	}

	// Ctrl-C stops the running turn. At the prompt it only prints a hint, so the
	// deferred cleanup (e.g. removing the container) still runs on ctrl-d.
	var intr interrupter
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	defer signal.Stop(sigs)
	go func() {
		for range sigs {
			if !intr.interrupt() {
				fmt.Print("\n(ctrl-d to quit)\n\033[34mYou\033[0m: ")
			}
		}
	}()

	if *sessionsDir != "" {
		fmt.Printf("Session %s (continue it later with -resume %s)\n", ag.SessionID, ag.SessionID)
	}
	fmt.Println("Chat with Claude (ctrl-c stops a turn, ctrl-d quits)")
	for {
		fmt.Print("\033[34mYou\033[0m: ")
		in, ok := readLine()
		if !ok {
			return
		}
		if strings.TrimSpace(in) == "" {
			continue
		}
		turnCtx, done := intr.turn(ctx)
		err := ag.Send(turnCtx, in)
		done()
		if err != nil {
			fmt.Printf("Error: %s\n", err)
		}
	}
}

// screen prints the events a person wants to see. user_message is what they
// just typed, and approval_resolved is their own answer, so both are skipped;
// turn_done errors are printed by the prompt loop, and model_response (token
// usage, max_tokens cut-offs) is summed up per turn in Emit.
//
// The model's text is printed as it streams in (text_delta). The
// assistant_text events that follow carry the same text, so they are skipped
// for a step whose text was streamed.
type screen struct {
	w        io.Writer
	midLine  bool  // streamed text has no newline yet
	streamed int64 // the last step whose text was streamed
}

func (s *screen) render(e session.Event) {
	if e.Type == session.TextDelta {
		if !s.midLine {
			fmt.Fprint(s.w, "\033[33mClaude\033[0m: ")
		}
		fmt.Fprint(s.w, e.Text)
		s.midLine, s.streamed = true, e.Step
		return
	}
	if s.midLine {
		fmt.Fprintln(s.w)
		s.midLine = false
	}
	switch e.Type {
	case session.AssistantText:
		if e.Step != s.streamed {
			fmt.Fprintf(s.w, "\033[33mClaude\033[0m: %s\n", e.Text)
		}
	case session.ToolCall:
		fmt.Fprintf(s.w, "\033[36m→ %s %s\033[0m\n", e.Tool, truncate(string(e.Input), 300))
	case session.ToolResult:
		fmt.Fprintf(s.w, "\033[90m  %s\033[0m\n", strings.ReplaceAll(truncate(e.Output, 200), "\n", "⏎"))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// approvalPrompt asks whether to run a tool call. The tool_call line just
// above shows the input. The reason and the "always" choice get lines of
// their own, as either can be long, so the question is a short last line
// and the answer is typed in the same place every time.
func approvalPrompt(w io.Writer, e session.Event) {
	fmt.Fprintf(w, "  \033[90mwhy: %s\033[0m\n", truncate(e.Reason, 300))
	choices := "[y/N]"
	if len(e.Rules) > 0 {
		fmt.Fprintf(w, "  \033[90ma = always allow %s for this session\033[0m\n", strings.Join(e.Rules, ", "))
		choices = "[y/a/N]"
	}
	fmt.Fprintf(w, "  \033[31mallow\033[0m %s? %s ", e.Tool, choices)
}
