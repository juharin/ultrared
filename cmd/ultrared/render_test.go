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
