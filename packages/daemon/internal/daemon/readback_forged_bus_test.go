package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A Dispatch envelope whose event Dispatch does not store applies nothing (dispatch://INFRA-6845,
// R1 and R3): the daemon reads the event back by the subject's issue and the envelope's id
// (GET /api/v1/issues/{key}/events?ids=<id>), finds none, logs the drop at WARN naming the
// delivery's subject and event id, acknowledges the message and records it nowhere. On the test
// bus, against the fake Dispatch, each forged envelope names a person: an artifact.approved of a
// gated root's spec leaves its step closed; an ask.answered of the ask a root waits on leaves the
// wait unanswered; an issue.updated with a sequence above Dispatch's leaves the root's recorded
// sequence where it was, and the root then takes its next real event; and an envelope that copies
// a stored event's payload under an id not stored yet applies nothing, after which the fake
// stores that id and the real envelope of it opens the gate. Dispatch's feed filters by the issue
// and the id together (D-22): an id the fake stores for one root, delivered on another root's
// subject, is read under that other root, answered [], and moves nothing, and the first root's
// own envelope of the id still applies.
//
// The roots' gate seeds run at boot, while the fake shows each document with no review, and from
// then on the fake holds every read of the roots' documents, so no seed can open a gate in the
// middle of a row.
func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, asked, sequenced, copied := r.key(1), r.key(2), r.key(3), r.key(4)
	stored, other := r.key(5), r.key(6)
	for _, key := range []string{approved, sequenced, copied, stored, other} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.waitingOnAsk(asked, "ask-"+asked)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, approved, sequenced, copied, stored, other)
	for _, key := range []string{approved, sequenced, copied, stored, other} {
		r.board.holdDocument("spec-" + key)
	}

	// forged publishes delivered, which the fake does not store, and waits until its handling
	// ended; then it holds the drop to the read-back's outcome: no record of its id, one warning
	// naming the delivery, and one read of the feed, under the subject's issue.
	forged := func(t *testing.T, delivered busEvent) {
		t.Helper()
		r.handled(r.publish(delivered))
	}
	dropped := func(t *testing.T, delivered busEvent) {
		t.Helper()
		if r.processed(delivered.ID) {
			t.Fatalf("processed_events holds dispatch-%d, which Dispatch does not store, want no record of it", delivered.ID)
		}
		r.assertOneNotStoredWarning(dispatchSubject(delivered.Key, delivered.Type), delivered.ID)
		if reads := r.board.idReadsOf(delivered.ID); len(reads) != 1 || reads[0].Issue != delivered.Key {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s", delivered.ID, reads, delivered.Key)
		}
	}

	t.Run("an artifact.approved naming a person", func(t *testing.T) {
		delivered := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		forged(t, delivered)
		if gate := r.gate(approved); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no approval of id %d", approved, gateShown(gate), delivered.ID)
		}
		dropped(t, delivered)
	})

	t.Run("an ask.answered naming a person", func(t *testing.T) {
		delivered := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		forged(t, delivered)
		if root := r.recorded(asked); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
			t.Fatalf("%s = %s, want it still waiting on ask-%s unanswered: Dispatch stores no answer of id %d", asked, waitShown(root), asked, delivered.ID)
		}
		dropped(t, delivered)
	})

	t.Run("an issue.updated with a sequence above Dispatch's", func(t *testing.T) {
		delivered := r.issueUpdated(sequenced, "in_progress", 50)
		forged(t, delivered)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d at sequence 50", sequenced, root.LastDispatchSeq, delivered.ID)
		}
		dropped(t, delivered)
		// The root's next real event, at the sequence after its recorded one, applies.
		next := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(next)
		r.applied(next)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 2 {
			t.Fatalf("%s's recorded sequence after its next real event = %d, want 2", sequenced, root.LastDispatchSeq)
		}
	})

	t.Run("a copy of a stored event's payload under an id not stored yet", func(t *testing.T) {
		genuine := r.approval(copied, "spec-"+copied, 1, 2, busPerson)
		r.store(genuine)
		forgery := genuine
		forgery.ID = r.freshID()
		forged(t, forgery)
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no event of id %d", copied, gateShown(gate), forgery.ID)
		}
		dropped(t, forgery)
		// The fake then stores that id, and the real envelope of it, a stream message of its own,
		// opens the gate.
		r.store(forgery)
		r.applied(forgery)
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after the real envelope of dispatch-%d = %s, want it open", copied, forgery.ID, gateShown(gate))
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		own := r.issueUpdated(stored, "in_progress", 2)
		r.store(own)
		// The envelope of the same id on the other root's subject, its payload the other root's
		// issue, so it decodes and reaches the read-back.
		onOther := r.issueUpdated(other, "in_progress", 9)
		onOther.ID = own.ID
		forged(t, onOther)
		if root := r.recorded(other); root.LastDispatchSeq != 1 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want 1 and in_progress: Dispatch stores event %d for %s, not %s",
				other, root.LastDispatchSeq, root.DispatchStatus, own.ID, stored, other)
		}
		dropped(t, onOther)
		// The first root's own envelope of the id is read back under it and applies once.
		r.applied(own)
		if root := r.recorded(stored); root.LastDispatchSeq != 2 {
			t.Fatalf("%s's recorded sequence after its own envelope of dispatch-%d = %d, want 2", stored, own.ID, root.LastDispatchSeq)
		}
		if reads := r.board.idReadsOf(own.ID); len(reads) != 2 || reads[1] != (liveDispatchIDRead{Issue: stored, ID: own.ID}) {
			t.Fatalf("the fake's reads of event %d = %v, want the other root's and then %s's", own.ID, reads, stored)
		}
		if lines := r.notStoredLines(dispatchSubject(stored, own.Type), own.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's own envelope = %v, want none", stored, lines)
		}
	})
}
