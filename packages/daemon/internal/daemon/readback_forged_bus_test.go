package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	asked, sequenced, copied := r.key(2), r.key(3), r.key(4)
	stored, other := r.key(5), r.key(6)
	for _, key := range []string{sequenced, copied, stored, other} {
		r.seedRoot(r.rootAt(key, phase.Admitted))
	}
	r.waitingOnAsk(asked, "ask-"+asked)
	r.boot()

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
		r.applied(next)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 2 {
			t.Fatalf("%s's recorded sequence after its next real event = %d, want 2", sequenced, root.LastDispatchSeq)
		}
	})

	t.Run("a copy of a stored event's payload under an id not stored yet", func(t *testing.T) {
		genuine := r.issueUpdated(copied, "in_progress", 2)
		r.store(genuine)
		forgery := genuine
		forgery.ID = r.freshID()
		forged(t, forgery)
		if root := r.recorded(copied); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d", copied, root.LastDispatchSeq, forgery.ID)
		}
		dropped(t, forgery)
		r.store(forgery)
		r.applied(forgery)
		if root := r.recorded(copied); root.LastDispatchSeq != 2 {
			t.Fatalf("%s's recorded sequence after the real envelope of dispatch-%d = %d, want 2", copied, forgery.ID, root.LastDispatchSeq)
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		own := r.issueUpdated(stored, "in_progress", 2)
		r.store(own)
		onOther := r.issueUpdated(other, "in_progress", 9)
		onOther.ID = own.ID
		forged(t, onOther)
		if root := r.recorded(other); root.LastDispatchSeq != 1 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want 1 and in_progress: Dispatch stores event %d for %s, not %s",
				other, root.LastDispatchSeq, root.DispatchStatus, own.ID, stored, other)
		}
		dropped(t, onOther)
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
