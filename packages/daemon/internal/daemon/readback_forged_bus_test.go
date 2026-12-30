package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	ahead, asked, sequenced, copied, stored, other := r.key(1), r.key(2), r.key(3), r.key(4), r.key(5), r.key(6)
	r.seedRoot(r.rootAt(sequenced, phase.Admitted))
	r.waitingOnAsk(asked, "ask-"+asked)
	for _, key := range []string{ahead, copied, stored, other} {
		r.parkedRoot(key, "spec-"+key)
	}
	r.board.sequence(other, "A1", 2)
	r.boot()
	release := r.board.holdWrites()
	defer release()

	returned := func(t *testing.T, delivered busEvent) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("the issue worker's return of dispatch-%d", delivered.ID), func() bool {
			return len(r.lines(intake.IssueWorkerUnsettledLine, map[string]any{"issue": delivered.Key, "event": delivered.ID})) > 0
		})
		if r.processed(delivered.ID) {
			t.Fatalf("processed_events holds dispatch-%d, which Dispatch does not store for %s, want no record of it", delivered.ID, delivered.Key)
		}
	}
	dropped := func(t *testing.T, delivered busEvent) {
		t.Helper()
		r.handled(r.publish(delivered))
		if r.processed(delivered.ID) {
			t.Fatalf("processed_events holds dispatch-%d, which Dispatch does not store for %s, want no record of it", delivered.ID, delivered.Key)
		}
		lines := r.lines(intake.DispatchEventNotStoredLine, map[string]any{"issue": delivered.Key, "event_id": intake.DispatchEventID(delivered.ID)})
		if len(lines) != 1 || lines[0]["level"] != "WARN" {
			t.Fatalf("lines %q naming %s and dispatch-%d = %v, want exactly one at WARN", intake.DispatchEventNotStoredLine, delivered.Key, delivered.ID, lines)
		}
		if reads := r.board.idReadsOf(delivered.ID); len(reads) == 0 || reads[0].Issue != delivered.Key {
			t.Fatalf("the fake's reads of event %d = %v, want the issue worker to look it up under %s", delivered.ID, reads, delivered.Key)
		}
	}
	readNothing := func(t *testing.T, delivered busEvent) {
		t.Helper()
		if reads := r.board.idReadsOf(delivered.ID); len(reads) != 0 {
			t.Fatalf("the fake's reads of event %d = %v, want none: Dispatch shows %s below revision %d", delivered.ID, reads, delivered.Key, delivered.Seq)
		}
	}

	t.Run("an artifact.approved above Dispatch's revision", func(t *testing.T) {
		delivered := r.approval(ahead, "spec-"+ahead, 1, 2, busPerson)
		r.publish(delivered)
		returned(t, delivered)
		readNothing(t, delivered)
		if r.handoverPending(ahead) {
			t.Fatalf("a person's handover of %s is pending, want none: Dispatch stores no approval of id %d", ahead, delivered.ID)
		}
	})

	t.Run("an ask.answered above Dispatch's revision", func(t *testing.T) {
		delivered := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		r.publish(delivered)
		returned(t, delivered)
		readNothing(t, delivered)
		if root := r.recorded(asked); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
			t.Fatalf("%s = %s, want it still waiting on ask-%s unanswered: Dispatch stores no answer of id %d", asked, waitShown(root), asked, delivered.ID)
		}
	})

	t.Run("an issue.updated with a sequence above Dispatch's", func(t *testing.T) {
		delivered := r.issueUpdated(sequenced, "in_progress", 50)
		r.publish(delivered)
		returned(t, delivered)
		readNothing(t, delivered)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d at sequence 50", sequenced, root.LastDispatchSeq, delivered.ID)
		}
	})

	t.Run("a copy of a stored approval under an id Dispatch does not store", func(t *testing.T) {
		genuine := r.approval(copied, "spec-"+copied, 1, 2, busPerson)
		r.store(genuine)
		forgery := genuine
		forgery.ID = r.freshID()
		dropped(t, forgery)
		if r.handoverPending(copied) {
			t.Fatalf("a person's handover of %s is pending, want none: Dispatch stores no event of id %d", copied, forgery.ID)
		}
		r.publish(genuine)
		r.waitProcessed(genuine.ID)
		if !r.handoverPending(copied) {
			t.Fatalf("the stored approval dispatch-%d of %s queued no person's handover", genuine.ID, copied)
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		own := r.approval(stored, "spec-"+stored, 1, 2, busPerson)
		r.store(own)
		onOther := r.approval(other, "spec-"+other, 1, 2, busPerson)
		onOther.ID = own.ID
		dropped(t, onOther)
		if r.handoverPending(other) {
			t.Fatalf("a person's handover of %s is pending, want none: Dispatch stores event %d for %s, not %s", other, own.ID, stored, other)
		}
		r.publish(own)
		r.waitProcessed(own.ID)
		if !r.handoverPending(stored) || r.handoverPending(other) {
			t.Fatalf("handovers pending of %s = %t and %s = %t after %s's own envelope of dispatch-%d, want true and false",
				stored, r.handoverPending(stored), other, r.handoverPending(other), stored, own.ID)
		}
	})
}
