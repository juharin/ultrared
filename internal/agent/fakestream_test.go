package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// writeStream answers a fake Messages request the way the streaming API does:
// server-sent events from message_start to message_stop. Text blocks arrive
// in two text_delta chunks, so tests see more than one delta per block, and
// tool inputs as one input_json_delta. content uses the same shapes as a
// non-streaming response body.
func writeStream(t *testing.T, w http.ResponseWriter, content []map[string]any, stop string, usage map[string]int) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(typ string, data map[string]any) {
		data["type"] = typ
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
	}

	start := map[string]int{}
	for k, v := range usage {
		if k != "output_tokens" {
			start[k] = v
		}
	}
	start["output_tokens"] = 1
	send("message_start", map[string]any{"message": map[string]any{
		"id": "msg", "type": "message", "role": "assistant", "model": "fake",
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": start,
	}})
	for i, block := range content {
		switch block["type"] {
		case "text":
			text := block["text"].(string)
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			half := len(text) / 2
			for _, part := range []string{text[:half], text[half:]} {
				send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": part}})
			}
		case "tool_use":
			input, err := json.Marshal(block["input"])
			if err != nil {
				t.Fatal(err)
			}
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{
				"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{},
			}})
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		default:
			t.Fatalf("writeStream: unknown block type %v", block["type"])
		}
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]int{"output_tokens": usage["output_tokens"]},
	})
	send("message_stop", map[string]any{})
}
