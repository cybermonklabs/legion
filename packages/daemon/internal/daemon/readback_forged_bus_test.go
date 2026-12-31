package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
		next := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(next)
		r.serveStoredHistory(sequenced)
		// The issue's worker takes a status event by reading the issue and its history. It marks no
		// processed event and moves no recorded sequence for a status the record already holds: the
		// event is taken once its notification is acknowledged without a drop.
		r.handled(r.publish(next))
		if lines := r.notStoredLines(dispatchSubject(sequenced, next.Type), next.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's real event dispatch-%d = %v, want none: the forged event at 50 must not stop it", sequenced, next.ID, lines)
		}
		if root := r.recorded(sequenced); root.LastDispatchSeq > 2 {
			t.Fatalf("%s's recorded sequence after its next real event = %d, want at most 2", sequenced, root.LastDispatchSeq)
		}
	})

	t.Run("a copy of a stored event's payload under an id not stored yet", func(t *testing.T) {
		genuine := r.approval(copied, "spec-"+copied, 1, 2, busPerson)
		r.store(genuine)
		r.serveStoredHistory(copied)
		forgery := genuine
		forgery.ID = r.freshID()
		forged(t, forgery)
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no event of id %d", copied, gateShown(gate), forgery.ID)
		}
		dropped(t, forgery)
		// Dispatch then stores an event of that id, the next in the issue's history: its envelope applies.
		envelope := forgery
		envelope.Seq = genuine.Seq + 1
		r.store(envelope)
		r.applied(envelope)
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after the real envelope of dispatch-%d = %s, want it open", copied, envelope.ID, gateShown(gate))
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		own := r.issueUpdated(stored, "backlog", 2)
		r.store(own)
		onOther := r.issueUpdated(other, "in_progress", 9)
		onOther.ID = own.ID
		forged(t, onOther)
		if root := r.recorded(other); root.LastDispatchSeq != 1 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want 1 and in_progress: Dispatch stores event %d for %s, not %s",
				other, root.LastDispatchSeq, root.DispatchStatus, own.ID, stored, other)
		}
		dropped(t, onOther)
		r.board.show(stored, "backlog")
		r.board.feed(stored, own.Seq)
		r.handled(r.publish(own))
		wantReads := []liveDispatchIDRead{{Issue: other, ID: own.ID}, {Issue: stored, ID: own.ID}}
		if reads := r.board.idReadsOf(own.ID); !slices.Equal(reads, wantReads) {
			t.Fatalf("the Dispatch reads of event %d = %v; want %v", own.ID, reads, wantReads)
		}
		if root := r.recorded(stored); root.LastDispatchSeq != own.Seq || root.DispatchStatus != "backlog" ||
			root.StoppedBy != stored || !r.processed(own.ID) {
			t.Fatalf("%s is at sequence %d, status %q, stopped by %q; want its event %d applied at sequence %d and its own stop",
				stored, root.LastDispatchSeq, root.DispatchStatus, root.StoppedBy, own.ID, own.Seq)
		}
		if lines := r.notStoredLines(dispatchSubject(stored, own.Type), own.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's own envelope = %v, want none", stored, lines)
		}
	})

	t.Run("a missing event alongside a failed close read", requireMissingEventKeepsCloseReadFailure)
	t.Run("a missing stop notification retries after another failure", func(t *testing.T) {
		proof := newLiveProofThrough(t, workflowConfig(t, r.cfg.NatsURLs[0]), r.js, true)
		requireMissingStopWarning(t, newBusRigOn(proof))
	})
}
