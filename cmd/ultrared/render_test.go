package main

import (
	"strings"
	"testing"

	"github.com/juharin/ultrared/internal/session"
)

// The streamed text appears once: as it arrives, not again when the
// response's assistant_text follows.
func TestScreenStreamsText(t *testing.T) {
	var out strings.Builder
	s := &screen{w: &out}
	for _, e := range []session.Event{
		{Type: session.UserMessage, Text: "hi"},
		{Type: session.TextDelta, Step: 1, Text: "Look"},
		{Type: session.TextDelta, Step: 1, Text: "ing."},
		{Type: session.ModelResponse, Step: 1, StopReason: "tool_use"},
		{Type: session.AssistantText, Step: 1, Text: "Looking."},
		{Type: session.ToolCall, Step: 1, Tool: "bash", Input: []byte(`{"command":"ls"}`)},
		{Type: session.ToolResult, Step: 1, Output: "a.txt"},
		{Type: session.ModelResponse, Step: 2, StopReason: "end_turn"},
		{Type: session.AssistantText, Step: 2, Text: "Not streamed."}, // e.g. a client without deltas
		{Type: session.TextDelta, Step: 3, Text: "Cut"},
		{Type: session.TurnDone, Error: "context canceled"},
	} {
		s.render(e)
	}
	want := "\033[33mClaude\033[0m: Looking.\n" +
		"\033[36m→ bash {\"command\":\"ls\"}\033[0m\n" +
		"\033[90m  a.txt\033[0m\n" +
		"\033[33mClaude\033[0m: Not streamed.\n" +
		"\033[33mClaude\033[0m: Cut\n"
	if got := out.String(); got != want {
		t.Errorf("screen output:\n got %q\nwant %q", got, want)
	}
}

// The question is a short last line, whatever the reason and the rules: a
// long reason used to wrap, and the answer landed mid-line (session
// f71ed7d73a3e).
func TestApprovalPrompt(t *testing.T) {
	long := "no rule matches sed -i s/" + strings.Repeat("x", 400) + "/ src/App.test.jsx"
	for _, tc := range []struct {
		e    session.Event
		last string
	}{
		{session.Event{Tool: "bash", Reason: long}, "allow\033[0m bash? [y/N] "},
		{session.Event{Tool: "bash", Reason: "no rule matches make", Rules: []string{"bash(make)"}}, "allow\033[0m bash? [y/a/N] "},
	} {
		var out strings.Builder
		approvalPrompt(&out, tc.e)
		lines := strings.Split(out.String(), "\n")
		last := lines[len(lines)-1]
		if !strings.HasSuffix(last, tc.last) || len(last) > 40 {
			t.Errorf("last line %q, want a short one ending in %q", last, tc.last)
		}
		if !strings.Contains(lines[0], "why: no rule matches") || len(lines[0]) > 330 {
			t.Errorf("reason line %q, want the reason, truncated", lines[0])
		}
		if len(tc.e.Rules) > 0 && !strings.Contains(out.String(), "a = always allow bash(make)") {
			t.Errorf("no always-allow line in %q", out.String())
		}
	}
}
