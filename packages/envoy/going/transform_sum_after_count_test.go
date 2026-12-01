package going_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestASumAfterACountNeverDrawsAnotherNumber: the tester's red test (INFRA-1588, the panel's
// "how many blocked issues are in DEMO?" at 4f161a69, runs 04da3bae and 3f8c018f). The model chained a
// group by blocked_by, a count of each group, a filter that drops the group none, and a sum of the
// count; the chain was taken and drew a metric of 0 blocked issues beside an answer, and a table of
// the same run, that say 1 (DEMO-31, blocked by DEMO-30). A sum after a count must add the counts the
// chain wrote for the groups it keeps, or be refused with words; it may never answer a number no
// group holds. Each row is one of the two chains the model wrote: the chain answers one row, the
// group DEMO-30, whose sum column holds 1, or a refusal. The last row is the control, the same rows
// counted with no sum, which answers 1.
func TestASumAfterACountNeverDrawsAnotherNumber(t *testing.T) {
	t.Parallel()
	const rows = `[{"key":"DEMO-29","blocked_by":[]},{"key":"DEMO-30","blocked_by":[]},{"key":"DEMO-31","blocked_by":["DEMO-30"]},{"key":"DEMO-32","blocked_by":null}]`
	for _, row := range []struct{ name, chain, column string }{
		{
			name:   "the sum of a count the chain named n",
			chain:  `[{"op":"group","field":"blocked_by"},{"op":"count","as":"n"},{"op":"filter","field":"blocked_by","is_not":"none"},{"op":"sum","field":"n","as":"blocked"}]`,
			column: "blocked",
		},
		{
			name:   "the sum of a count written over its own column",
			chain:  `[{"op":"group","field":"blocked_by"},{"op":"count","as":"issues"},{"op":"filter","field":"blocked_by","is_not":"none"},{"op":"sum","field":"issues","as":"issues"}]`,
			column: "issues",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := runChain(t, row.chain, rows)
			if err != nil {
				if strings.TrimSpace(err.Error()) == "" {
					t.Errorf("the chain was refused with no words")
				}
				return
			}
			var answer []map[string]any
			if err := json.Unmarshal([]byte(got), &answer); err != nil {
				t.Fatalf("the chain answered %s, which is no list of rows: %v", got, err)
			}
			if len(answer) != 1 || answer[0][row.column] != float64(1) {
				t.Errorf("the chain answered %s, want one row whose %s is 1, or a refusal: DEMO-31 alone is blocked", got, row.column)
			}
		})
	}
	t.Run("control: the groups the filter keeps, counted", func(t *testing.T) {
		t.Parallel()
		got, err := runChain(t, `[{"op":"group","field":"blocked_by"},{"op":"filter","field":"blocked_by","is_not":"none"},{"op":"count","as":"blocked"}]`, rows)
		if want := `[{"blocked":1,"blocked_by":"DEMO-30"}]`; err != nil || got != want {
			t.Errorf("the chain answered %s, %v; want %s", got, err, want)
		}
	})
}
