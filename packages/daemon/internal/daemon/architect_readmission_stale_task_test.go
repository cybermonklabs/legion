package daemon

import "testing"

func TestAReadmittedArchitectIsNotSentTheUnconfirmedTaskOfTheRunBefore(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	initialStart := r.queuedArchitectStart(1, 1)
	r.runStarts()
	r.bringUp()
	held := r.recordedStartDelivery(initialStart)
	if !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's task before the park = %#v, want delivery %q still unconfirmed", held, held.ID)
	}
	initial := r.prompts()
	if len(initial) != 1 || initial[0].DeliveryID != held.ID || initial[0].SendID == "" {
		t.Fatalf("before parking the architect was prompted %+v, want one send of delivery %q from start row %d",
			initial, held.ID, initialStart.row.ID)
	}

	r.park()
	r.runSuspend()
	generation := r.handBack()
	start := r.queuedArchitectStart(generation, 2)
	sent := len(r.prompts())
	r.runStarts()
	replacement := r.recordedStartDelivery(start)
	r.bringUp()

	prompts := r.prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the re-admitted architect was sent no prompts, want delivery %q from start row %d", replacement.ID, start.row.ID)
	}
	if first := prompts[0].DeliveryID; first == held.ID || first != replacement.ID {
		t.Fatalf("the re-admitted architect's first delivery was %q, want %q from start row %d of generation %d entry %d, after retiring %q",
			first, replacement.ID, start.row.ID, replacement.Generation, replacement.Entry, held.ID)
	}
	for _, prompt := range prompts[1:] {
		if prompt.DeliveryID == held.ID {
			t.Fatalf("the re-admitted architect was sent retired delivery %q after replacement %q", held.ID, replacement.ID)
		}
	}
	if pending := r.machine().Claim().Pending; pending != nil && pending.Generation != generation {
		t.Fatalf("the re-admitted architect holds %#v, want generation %d if a task is still pending", pending, generation)
	}
}
