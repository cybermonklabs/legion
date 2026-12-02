package supervise

import (
	"testing"
)

// A take sent while the claim is in a turn is refused in-turn: the worker's host is busy, and a
// task taken into it would run behind whatever that turn is doing. The refusal is recorded at the
// value's revision, so the end of the turn writes the value again (offerPending), and the take
// after it is accepted.
func TestTakeIsRefusedInTurnAndTheTurnsEndWritesTheValueAgain(t *testing.T) {
	h := newTakeHarness(t)
	h.manualTakes()
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)

	h.must(RequestDeliver{Claim: testToken, Task: "after this turn"})
	h.wantRefused(HoldInTurn)
	written := len(h.taskValues().written())

	h.must(StreamTurnEnd{Claim: testToken})

	if got := len(h.taskValues().written()); got != written+1 {
		t.Fatalf("the turn's end wrote %d values, want one: the take was refused at the latest revision", got-written)
	}
	if text := h.mustTake(); text != "after this turn" {
		t.Errorf("the take after the turn was answered %q, want the task queued during the turn", text)
	}
}
