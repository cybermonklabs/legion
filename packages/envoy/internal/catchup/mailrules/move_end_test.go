package mailrules_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

func TestAMoveEndsOnlyTheEntryThatTheToolHasRead(t *testing.T) {
	t.Parallel()
	list := &mailrules.ListEntry{LogID: "l", Number: 100, Kind: "list"}
	end := &mailrules.ListEntry{LogID: "l", Number: 200, Kind: "move_end"}
	read, other := &mailrules.LogPosition{LogID: "l", LogSeq: 100}, &mailrules.LogPosition{LogID: "old", LogSeq: 100}
	for _, tc := range []struct {
		name   string
		facts  mailrules.MoveEndFacts
		status string
		write  bool
	}{
		{"no entry", mailrules.MoveEndFacts{Entry: read, Move: 7}, "ended", false},
		{"the entry that was read", mailrules.MoveEndFacts{Last: list, LastCameBy: 5, Entry: read, Move: 7}, "ended", true},
		{"only counted", mailrules.MoveEndFacts{Last: list, Entry: read, Move: 7, CountOnly: true}, "counted", false},
		{"only counted, before the change has a number", mailrules.MoveEndFacts{Last: list, LastCameBy: 5, Entry: read, CountOnly: true}, "counted", false},
		{"the same number under another log", mailrules.MoveEndFacts{Last: list, Entry: other, Move: 7}, "changed", false},
		{"none was read", mailrules.MoveEndFacts{Last: list, Move: 7}, "changed", false},
		{"a repeat", mailrules.MoveEndFacts{Last: end, LastCameBy: 5, LastLeftBy: 7, Entry: read, Move: 7}, "ended", false},
		{"the end of an earlier move", mailrules.MoveEndFacts{Last: end, LastLeftBy: 5, Entry: &mailrules.LogPosition{LogID: "l", LogSeq: 200}, Move: 7}, "ended", true},
		{"a list that came by a later move", mailrules.MoveEndFacts{Last: list, LastCameBy: 9, Entry: read, Move: 7}, "later_stay", false},
		{"a list that came by the same move", mailrules.MoveEndFacts{Last: list, LastCameBy: 7, Entry: read, Move: 7}, "later_stay", false},
		{"the end of a later move", mailrules.MoveEndFacts{Last: end, LastLeftBy: 9, Entry: read, Move: 7}, "later_stay", false},
	} {
		if got := mailrules.EndByMove(tc.facts); got != (mailrules.MoveEndDecision{Status: tc.status, Write: tc.write}) {
			t.Errorf("%s: got %+v", tc.name, got)
		}
	}
}
