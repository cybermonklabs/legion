package api

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestLegionIssueAndBoardKeepEqualDependencySpellings(t *testing.T) {
	t.Parallel()
	for _, targets := range [][]string{nil, {}, {"CORE-3", "CORE-2"}} {
		const key = "CORE-1"
		state := legion.IssueState{Phase: legion.PhaseAwaitingChildren}
		current := legion.IssueCurrent{
			Recorded: true, State: state,
			Admission: &legion.Admission{Blocked: []legion.BlockedIssue{{Issue: key, BlockedBy: targets}}},
		}
		var population legionBoardPopulation
		card := population.card(&legionBoardIssue{key: key, state: state}, targets, 0)
		for name, answer := range map[string]any{
			"the issue's Legion state": legionIssueStateOf(key, current),
			"the board's card":         card,
			"the board's wait":         cardWaiting(&card, legion.ColumnAwaitingChildren, false),
		} {
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			requireIssueWaits(t, name, fields, targets)
		}
	}
}
