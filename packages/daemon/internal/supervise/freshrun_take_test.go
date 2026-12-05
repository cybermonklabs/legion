package supervise

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAFreshClaimsFirstTurnServesNoRunAndTheTaskIsDroppedOnceThePhaseLeft(t *testing.T) {
	issuePhase := phase.Testing
	generation := uint64(0)
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) {
		d.PhaseHolds = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
			p, run := d.Phase, d.Generation
			return p == issuePhase && run == generation, nil
		}
	})
	h.manualTakes()
	h.reach(StateReady)

	// The phase's task is queued for run 7, and the worker has not taken it.
	generation = 7
	h.must(RequestDeliver{Claim: testToken, Task: "test the branch", Phase: issuePhase, Generation: 7})

	// An Envoy message starts the claim's first turn, with no take behind it: the claim serves no
	// run of its own, and the completion route reads the held task of the current run itself.
	h.must(StreamTurnStart{Claim: testToken})
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("the claim serves run %d during a turn before any take, want none: no take reached the task", run)
	}
	if p := h.pending(); p.Generation != 7 || p.taken() {
		t.Fatalf("pending %+v, want the untaken task of run 7 the completion route falls back to", p)
	}

	// The completion is accepted on that fallback, and the issue leaves testing with it. The turn
	// then ends, and the worker's take of the task it did is dropped rather than accepted.
	issuePhase = phase.Reviewing
	h.must(StreamTurnEnd{Claim: testToken})
	if answer := h.take(); answer.Outcome != TakeOutcomeDropped {
		t.Fatalf("the take after the phase left = %+v, want it dropped", answer)
	}

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim still holds %+v, want the completed phase's task retired", p)
	}
	if stored := h.store.load(testToken); stored.Pending != nil {
		t.Fatalf("the store still holds %+v, want the task retired durably", stored.Pending)
	}
	if _, held := h.taskValues().value(testToken); held {
		t.Fatal("the bucket still holds the dropped task's value")
	}
	h.wantPrompts(0)
}
