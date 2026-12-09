package main

import (
	"fmt"

	"github.com/juharin/ultrared/internal/session"
)

// tokenTally adds up the usage of model responses, e.g. over one turn.
type tokenTally struct {
	requests                       int
	input, cacheRead, cacheWritten int64 // input is the whole input, cached parts included
	output                         int64
}

func (t *tokenTally) add(u *session.Usage) {
	if u == nil {
		return
	}
	t.requests++
	t.input += u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	t.cacheRead += u.CacheReadInputTokens
	t.cacheWritten += u.CacheCreationInputTokens
	t.output += u.OutputTokens
}

func (t *tokenTally) total() int64 { return t.input + t.output }

// String is one line for the terminal, or "" when nothing was counted.
func (t *tokenTally) String() string {
	if t.requests == 0 {
		return ""
	}
	requests := "1 request"
	if t.requests != 1 {
		requests = fmt.Sprintf("%d requests", t.requests)
	}
	return fmt.Sprintf("%s · input %s tokens (%s from cache, %s written to it) · output %s",
		requests, kilo(t.input), kilo(t.cacheRead), kilo(t.cacheWritten), kilo(t.output))
}

// kilo formats a token count briefly: 950, 7.5k.
func kilo(n int64) string {
	if n < 1000 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}
