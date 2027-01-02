//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"testing"
)

type QuotedWords struct {
	quote      string
	occurrence int
	None       bool
}

func Quoting(quote string, occurrence int) QuotedWords {
	return QuotedWords{quote: quote, occurrence: occurrence}
}

func (w QuotedWords) String() string {
	if w.None {
		return "neither quote nor occurrence"
	}
	return fmt.Sprintf("quote %q at occurrence %d", w.quote, w.occurrence)
}

func ReplyBlocksIn(t *testing.T, step string, body []byte, id string) []map[string]any {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("%s: decode %s: %v", step, body, err)
	}
	var blocks []map[string]any
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if block, carried := value["reply_block"]; carried && value["id"] == id {
				held, _ := block.(map[string]any)
				blocks = append(blocks, held)
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(answer)
	return blocks
}

func RequireQuoted(t *testing.T, step string, body []byte, id string, want QuotedWords) {
	t.Helper()
	blocks := ReplyBlocksIn(t, step, body, id)
	if len(blocks) == 0 {
		t.Fatalf("%s: no reply_block of reply %s in %s", step, id, body)
	}
	for _, block := range blocks {
		if block == nil {
			t.Fatalf("%s: reply %s's reply_block is null in %s, want the block it answers", step, id, body)
		}
		quote, quoted := block["quote"]
		occurrence, counted := block["occurrence"]
		if want.None && !quoted && !counted || !want.None && quote == want.quote && occurrence == float64(want.occurrence) {
			continue
		}
		t.Fatalf("%s: reply %s's reply_block = %v, want %s", step, id, block, want)
	}
}

func WithQuote(input map[string]any, field, block, quote string, occurrence int) map[string]any {
	input[field] = block
	input["quote"] = quote
	if occurrence >= 0 {
		input["occurrence"] = occurrence
	}
	return input
}

func CallbackAs(session string, input map[string]any) map[string]any {
	input["actor"] = map[string]any{"kind": "session", "id": session}
	input["attempt"] = 1
	return input
}
