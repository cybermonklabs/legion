package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const forgedGiveUpDeliveries = 3

func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, asked, sequenced, copied := r.key(1), r.key(2), r.key(3), r.key(4)
	stored, other := r.key(5), r.key(6)
	for _, key := range []string{approved, sequenced, copied, stored, other} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.serveStoredHistory(approved, sequenced, copied, stored, other)
	r.waitingOnAsk(asked, "ask-"+asked)
	r.boot(func(o *overrides) {
		o.editIntakeSpec = func(spec *intake.ConsumerSpec) {
			spec.GiveUpDeliveries, spec.GiveUpAfter = forgedGiveUpDeliveries, time.Nanosecond
		}
	})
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
	givenUp := func(t *testing.T, delivered busEvent) {
		t.Helper()
		eventID := intake.DispatchEventID(delivered.ID)
		if r.processed(delivered.ID) {
			t.Fatalf("processed_events holds %s, which Dispatch does not store at its revision, want no record of it", eventID)
		}
		retries := r.lines("intake: the issue worker could not settle the notification", map[string]any{"event_id": eventID})
		if len(retries) != forgedGiveUpDeliveries-1 {
			t.Fatalf("%s was returned to JetStream %d times before its give-up, want %d: %v", eventID, len(retries), forgedGiveUpDeliveries-1, retries)
		}
		for i, retry := range retries {
			if want := float64(time.Second << i); retry["retry_in"] != want {
				t.Fatalf("delivery %d of %s comes back in %v ns, want %v: the delay doubles from a second", i+1, eventID, retry["retry_in"], want)
			}
		}
		if given := r.lines("intake: a message was given up", map[string]any{"event_id": eventID}); len(given) != 1 || given[0]["reason"] != string(record.GiveUpBound) {
			t.Fatalf("give-up lines naming %s = %v, want one at the bound", eventID, given)
		}
		var failures int
		var reason string
		r.seed("a read of the intake failures of "+eventID, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select count(*), coalesce(max(give_up_reason), '') from intake_failures where event_id = $1`, eventID).Scan(&failures, &reason)
		})
		if failures != 1 || reason != string(record.GiveUpBound) {
			t.Fatalf("intake_failures holds %d rows of %s, given up for %q, want one given up at the bound", failures, eventID, reason)
		}
		if lines := r.notStoredLines(dispatchSubject(delivered.Key, delivered.Type), delivered.ID); len(lines) != 0 {
			t.Fatalf("drop lines naming %s = %v, want none: Dispatch never reached its revision", eventID, lines)
		}
		if reads := r.board.idReadsOf(delivered.ID); len(reads) != 0 {
			t.Fatalf("the fake's reads of event %d = %v, want none: Dispatch never reached its revision", delivered.ID, reads)
		}
	}

	t.Run("an artifact.approved naming a person", func(t *testing.T) {
		delivered := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		forged(t, delivered)
		if gate := r.gate(approved); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no approval of id %d", approved, gateShown(gate), delivered.ID)
		}
		givenUp(t, delivered)
	})

	t.Run("an ask.answered naming a person", func(t *testing.T) {
		delivered := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		forged(t, delivered)
		if root := r.recorded(asked); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
			t.Fatalf("%s = %s, want it still waiting on ask-%s unanswered: Dispatch stores no answer of id %d", asked, waitShown(root), asked, delivered.ID)
		}
		givenUp(t, delivered)
	})

	t.Run("an issue.updated with a sequence above Dispatch's", func(t *testing.T) {
		delivered := r.issueUpdated(sequenced, "in_progress", 50)
		forged(t, delivered)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d at sequence 50", sequenced, root.LastDispatchSeq, delivered.ID)
		}
		givenUp(t, delivered)
		next := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(next)
		r.handled(r.publish(next))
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
		r.store(forgery)
		r.applied(forgery)
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after the real envelope of dispatch-%d = %s, want it open", copied, forgery.ID, gateShown(gate))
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
		givenUp(t, onOther)
		r.handled(r.publish(own))
		t.Logf("the fake's reads of event %d: %v", own.ID, r.board.idReadsOf(own.ID))
		if lines := r.notStoredLines(dispatchSubject(stored, own.Type), own.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's own envelope = %v, want none", stored, lines)
		}
	})
}
