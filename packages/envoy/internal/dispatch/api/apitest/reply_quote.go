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
	none       bool
	withheld   bool
}

func Quoting(quote string, occurrence int) QuotedWords {
	return QuotedWords{quote: quote, occurrence: occurrence}
}

var (
	Unquoted = QuotedWords{none: true}
	Withheld = QuotedWords{none: true, withheld: true}
)

func (w QuotedWords) String() string {
	if w.withheld {
		return "quote_withheld with neither quote nor occurrence"
	}
	if w.none {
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
		if mark, marked := block["quote_withheld"]; marked != want.withheld || marked && mark != true {
			t.Errorf("%s: reply %s's reply_block = %v, want %s", step, id, block, want)
		}
		if want.none && !quoted && !counted || !want.none && quote == want.quote && occurrence == float64(want.occurrence) {
			continue
		}
		t.Errorf("%s: reply %s's reply_block = %v, want %s", step, id, block, want)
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
