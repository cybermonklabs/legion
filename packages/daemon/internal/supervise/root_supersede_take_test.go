package supervise

import (
	"errors"
	"slices"
	"testing"
)

// A task whose take is accepted is in the agent's hands: that take's turn is the session's next,
// and the text the worker runs in it is that task's. So the newer entry's task is refused, as any
// task behind a take is, and the row that carries it is retried.
func TestARootArchitectsTaskATakeHoldsIsNotSuperseded(t *testing.T) {
	h := newTakeHarnessOf(t, rootClaim())
	h.reach(StateReady)
	old, newer := startTask(rootToken, 3, 1, 1), startTask(rootToken, 15, 2, 2)
	h.must(old)
	if p := h.pending(); p.ID != old.ID || !p.awaitsStart() {
		t.Fatalf("the claim holds %+v, want the take of %s accepted and its turn to come", p, old.ID)
	}
	sent := len(h.prompts())

	err := h.handle(newer)

	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the newer entry's task was answered %v, want the pending-delivery refusal", err)
	}
	if p := h.pending(); p.ID != old.ID {
		t.Fatalf("pending %+v, want %s kept", p, old.ID)
	}
	if log := h.store.deliveryLog(); slices.Contains(log, "retire "+old.ID) {
		t.Fatalf("the delivery writes = %v, want %s never retired", log, old.ID)
	}
	h.wantPrompts(sent)
}
