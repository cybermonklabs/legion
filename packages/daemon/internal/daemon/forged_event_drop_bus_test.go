package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func gatedRootServingItsHistory(t *testing.T) (*busRig, string) {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	r.gatedRoot(key, "spec-"+key, 1)
	r.serveStoredHistory(key)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument("spec-" + key)
	return r, key
}

func (r *busRig) requireSpecStep(key string, open bool) {
	r.t.Helper()
	if gate := r.gate(key); record.GateOpen(gate) != open {
		r.t.Fatalf("the spec step of %s = %s, want open %t", key, gateShown(gate), open)
	}
}

func (r *busRig) requireDroppedUnapplied(forged busEvent) {
	r.t.Helper()
	if r.processed(forged.ID) {
		r.t.Fatalf("dispatch-%d, which Dispatch does not store, has a processed_events row", forged.ID)
	}
	if reads := r.board.idReadsOf(forged.ID); len(reads) == 0 {
		r.t.Fatalf("the issue worker dropped dispatch-%d without reading it by id from Dispatch", forged.ID)
	}
	r.assertOneNotStoredWarning(dispatchSubject(forged.Key, forged.Type), forged.ID)
}

func TestAnEventDispatchDidNotStoreAtItsRevisionIsDroppedAndTheNextRealEventApplies(t *testing.T) {
	t.Parallel()
	r, key := gatedRootServingItsHistory(t)
	artifact := "spec-" + key

	forged := r.approval(key, artifact, 1, 1, busPerson)
	r.handled(r.publish(forged))
	r.requireSpecStep(key, false)
	r.requireDroppedUnapplied(forged)

	real := r.approval(key, artifact, 1, 2, busPerson)
	r.store(real)
	r.applied(real)
	r.requireSpecStep(key, true)
}

func TestAForgedEventAboveTheRevisionIsDroppedOnceARealEventReachesItsSeq(t *testing.T) {
	t.Parallel()
	r, key := gatedRootServingItsHistory(t)

	forged := r.issueUpdated(key, "in_progress", 2)
	forgedSeq := r.publish(forged)
	testwait.Eventually(t, "a retry of the forged event above the revision", func() bool {
		return len(r.lines("intake: the issue worker could not settle the notification", map[string]any{"stream_seq": forgedSeq})) > 0
	})
	r.requireSpecStep(key, false)

	real := r.approval(key, "spec-"+key, 1, 2, busPerson)
	r.store(real)
	r.applied(real)
	r.requireSpecStep(key, true)

	r.handled(forgedSeq)
	r.requireDroppedUnapplied(forged)
}
