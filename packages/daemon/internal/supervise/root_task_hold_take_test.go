package supervise

import (
	"context"
	"testing"
)

// A take of a root architect's held task is refused while its root has nobody to hear it
// (root-hears): the decisions it names are told by an accepted take, so a take accepted now
// would tell them to a worker no person can answer. A turn the agent starts on its own meanwhile
// is not the task's, and its end retires nothing. Once the root has an architect to hear it, the
// ready writes the value again and the take is accepted with the task's text.
func TestTakeIsRefusedByRootHearsUntilTheRootHasAnArchitect(t *testing.T) {
	h := newBareTakeHarness(t)
	hears := false
	h.deps.RootHears = func(_ context.Context, c Claim, d Delivery) (bool, error) {
		if c.Token != rootToken || d.Generation == 0 || d.Phase != "" {
			t.Errorf("RootHears asked about claim %s and delivery %+v, want only the root architect's task of a run", c.Token, d)
		}
		return hears, nil
	}
	h.restore(restoredRootTakeTask())

	h.ready()

	h.wantPrompts(0)
	if answers := h.worker.answers; len(answers) != 1 || answers[0].Outcome != TakeOutcomeRefused || answers[0].Hold != HoldRootHears {
		t.Fatalf("the worker's takes were answered %+v, want one refused by %q", answers, HoldRootHears)
	}
	if p := h.pending(); p.taken() {
		t.Fatalf("pending delivery = %+v, want the held task untaken", p)
	}

	// The agent's own turn starts and ends. Neither is the task's: no take of it was accepted.
	h.must(StreamTurnStart{Claim: rootToken})
	if p := h.pending(); p.taken() {
		t.Fatalf("pending delivery = %+v after a turn the agent started itself, want it untaken", p)
	}
	h.must(StreamTurnEnd{Claim: rootToken})
	if p := h.m.Claim().Pending; p == nil || p.taken() {
		t.Fatalf("pending delivery after the turn ended = %+v, want the held task still waiting: a task nobody took is never retired", p)
	}
	h.wantPrompts(0)

	// The root runs again, and the take of the task it held is accepted.
	hears = true
	h.ready()
	if sent := h.wantPrompts(1)[0]; sent.Message != "a person decided on the tree" || sent.Number != 1 {
		t.Fatalf("take = %+v, want task 1, held while the root had nobody to hear it", sent)
	}
}
