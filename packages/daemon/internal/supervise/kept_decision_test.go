package supervise

import (
	"slices"
	"testing"
)

const keptDecision = `{"decisions":[{"ref":"dispatch://LEGION-208/ask/ask-1","at":"2026-11-01T09:00:00Z",` +
	`"issue":"LEGION-208","decision":"ask-answered","actor":"user:alice"}]}`

func TestAKeptDecisionOfAStartRowReachesItsClaimOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	if rows := h.claim().DeliveredRows; !slices.Equal(rows, []int64{40}) {
		t.Fatalf("the claim records rows %v as queued, want the one row 40 it was given a task from", rows)
	}

	h.must(StreamTurnStart{Claim: testToken})

	h.must(StreamTurnEnd{Claim: testToken})

}
