package main

import (
	"testing"

	"github.com/juharin/ultrared/internal/session"
)

func TestTokenTally(t *testing.T) {
	var tally tokenTally
	if got := tally.String(); got != "" {
		t.Errorf("empty tally = %q, want nothing", got)
	}
	tally.add(&session.Usage{InputTokens: 900, CacheReadInputTokens: 0, CacheCreationInputTokens: 3_000, OutputTokens: 150})
	if got, want := tally.String(), "1 request · input 3.9k tokens (0 from cache, 3.0k written to it) · output 150"; got != want {
		t.Errorf("tally = %q\n want %q", got, want)
	}
	tally.add(&session.Usage{InputTokens: 200, CacheReadInputTokens: 3_000, CacheCreationInputTokens: 400, OutputTokens: 1_250})
	tally.add(nil) // an event without usage is skipped
	want := "2 requests · input 7.5k tokens (3.0k from cache, 3.4k written to it) · output 1.4k"
	if got := tally.String(); got != want {
		t.Errorf("tally = %q\n want %q", got, want)
	}
}

func TestRecapCountsTokens(t *testing.T) {
	events := []session.Event{
		{Type: session.UserMessage, Text: "hi"},
		{Type: session.ModelResponse, Usage: &session.Usage{InputTokens: 1_000, OutputTokens: 200}},
		{Type: session.AssistantText, Text: "Hello."},
		{Type: session.TurnDone},
	}
	want := "1 earlier turn(s), 1.2k tokens. Last reply: Hello."
	if got := recap(events); got != want {
		t.Errorf("recap = %q\n want %q", got, want)
	}
}
