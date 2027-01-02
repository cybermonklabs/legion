package gateway

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestSideAnswerMatchesItsOwnTurn(t *testing.T) {
	const input = 7
	stale := event.TurnEnded{Turn: 1, Code: event.CodeDone, InputSeqs: []int64{2}}
	ours := event.TurnEnded{Turn: 2, Code: event.CodeDone, InputSeqs: []int64{6, input}}
	other := event.TurnEnded{Turn: 3, Code: event.CodeDone, InputSeqs: []int64{8}}
	for _, tc := range []struct {
		name  string
		turns []event.TurnEnded
		want  bool
	}{
		{"stale_success", []event.TurnEnded{stale}, false},
		{"coalesced", []event.TurnEnded{stale, ours}, true},
		{"reconnect", []event.TurnEnded{stale, ours, ours}, true},
		{"wrong_final_turn", []event.TurnEnded{ours, other}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observed btwTurns
			for _, turn := range tc.turns {
				observed.add(turn, input)
			}
			if got := observed.matchesEnd(); got != tc.want {
				t.Fatalf("matching the original input %d = %t, want %t", input, got, tc.want)
			}
		})
	}
}
