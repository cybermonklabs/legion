package supervise

import (
	"errors"
	"testing"
)

// A ready the agent sends again while it is in a turn leaves a suspension held for that turn
// held (reready): the hold runs at the turn's end, as every hold made in a turn does
// (holdSuspension, turnEnded), and the turn runs whole meanwhile. pi-legion sends its ready again
// from its capability schedule, and a turn can start between its read of the session and the ready
// reaching the daemon. A claim held in a compaction is working too, and waits for the
// compaction's end the same way.
//
// The negative control is reready running every hold the ready meets (before this change): the
// ready stops the process in the middle of the turn, cutting off the call the hold exists to keep.
func TestAReadySentAgainInATurnLeavesTheHoldForTheTurnsEnd(t *testing.T) {
	h := newTakeHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspension in a turn answered %v, want it held", err)
	}
	stops := len(h.calls("Suspend"))

	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})

	h.wantState(StateWorking)
	h.wantCalls("Suspend", stops)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateSuspended)
	h.wantCalls("Suspend", stops+1)
}
