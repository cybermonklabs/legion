package daemon

import (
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
		r.board.feed(key, 1)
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
	requireAppliedStop := func(t *testing.T, event busEvent) {
		t.Helper()
		root := r.recorded(event.Key)
		processed := r.processed(event.ID)
		if !processed || root.LastDispatchSeq != event.Seq || root.DispatchStatus != "backlog" ||
			root.StoppedBy != event.Key || root.StopSeq != event.Seq {
			t.Fatalf("dispatch-%d on %s: processed = %t, sequence = %d, Dispatch status = %q, stopped by = %q at %d; want processed and stopped by itself in backlog at sequence %d",
				event.ID, event.Key, processed, root.LastDispatchSeq, root.DispatchStatus, root.StoppedBy, root.StopSeq, event.Seq)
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
		next := r.issueUpdated(sequenced, "backlog", 2)
		r.board.show(sequenced, "backlog")
		r.store(next)
		r.board.feed(sequenced, next.Seq)
		r.handled(r.publish(next))
		requireAppliedStop(t, next)
		if lines := r.notStoredLines(dispatchSubject(sequenced, next.Type), next.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's next real event dispatch-%d = %v, want none", sequenced, next.ID, lines)
		}
		edit := r.issueUpdated(sequenced, "backlog", 3).with(map[string]any{
			"changed": []string{"title"},
			"title":   "Updated while in backlog",
		})
		r.store(edit)
		r.board.feed(sequenced, edit.Seq)
		r.handled(r.publish(edit))
		if reads := r.board.idReadsOf(edit.ID); len(reads) != 0 {
			t.Fatalf("the fake's reads of the title edit dispatch-%d = %v, want none: %s's snapshot at 3 holds it", edit.ID, reads, sequenced)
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
		r.applied(genuine)
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after the real envelope of dispatch-%d = %s, want it open", copied, genuine.ID, gateShown(gate))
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
		if r.processed(own.ID) {
			t.Fatalf("processed_events holds dispatch-%d before its own notification", own.ID)
		}
		if reads := r.board.idReadsOf(own.ID); len(reads) != 1 || reads[0] != (liveDispatchIDRead{Issue: other, ID: own.ID}) {
			t.Fatalf("the fake's reads of event %d before its own delivery = %v, want the other root's alone", own.ID, reads)
		}
		r.board.show(stored, "backlog")
		r.board.feed(stored, own.Seq)
		r.handled(r.publish(own))
		requireAppliedStop(t, own)
		if reads := r.board.idReadsOf(own.ID); len(reads) != 2 || reads[1] != (liveDispatchIDRead{Issue: stored, ID: own.ID}) {
			t.Fatalf("the fake's reads of event %d = %v, want the other root's and then %s's", own.ID, reads, stored)
		}
		if lines := r.notStoredLines(dispatchSubject(stored, own.Type), own.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's own envelope = %v, want none", stored, lines)
		}
	})
}
