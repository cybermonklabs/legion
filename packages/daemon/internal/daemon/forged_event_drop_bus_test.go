package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The first case and its helpers come from INFRA-9179's branch (commit 9610b44268fe).

const issueNotSettledLine = "intake: the issue worker could not settle the notification"

func gatedRootServingItsHistory(t *testing.T, tune ...func(*overrides)) (*busRig, string) {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	r.gatedRoot(key, "spec-"+key, 1)
	r.board.feed(key, r.recorded(key).LastDispatchSeq)
	r.boot(tune...)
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

// holdRevision makes the board answer key's workflow at revision at most revision until release, as
// a Dispatch whose workflow read stays behind the events it stores.
func (b *liveDispatch) holdRevision(key string, revision int64) (release func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revisionHeld == nil {
		b.revisionHeld = map[string]int64{}
	}
	b.revisionHeld[key] = revision
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.revisionHeld, key)
	}
}

func (r *busRig) intakeFailureOf(eventID string) (id int64, reason, closedHow, closedBy string) {
	r.t.Helper()
	r.seed("a read of the intake failure of "+eventID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select id, coalesce(give_up_reason, ''), coalesce(closed_how, ''), coalesce(closed_by, '')
			from intake_failures where event_id = $1`, eventID).Scan(&id, &reason, &closedHow, &closedBy)
	})
	return id, reason, closedHow, closedBy
}

func (r *busRig) replayGiveUp(id int64) api.ReplayedGiveUpView {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/intake/replay",
		api.OperatorIntakeReplayRequest{IntakeSelection: api.IntakeSelection{GiveUp: id}}, true)
	var replay api.IntakeReplayResponse
	if status != http.StatusOK || json.Unmarshal(body, &replay) != nil || len(replay.Replayed) != 1 || replay.Replayed[0].ID != id {
		r.t.Fatalf("the replay of give-up %d = %d %s, want 200 naming it", id, status, body)
	}
	return replay.Replayed[0]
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

// realEventBound bounds how long a real event published behind a forged one takes to apply. The
// real event's own notification applies it: a version that holds it behind the forged copy's
// returns takes the forged copy's redelivery delays instead.
const realEventBound = 10 * time.Second

func TestARealEventBehindAForgedOneAppliesWithinSeconds(t *testing.T) {
	t.Parallel()
	r, key := gatedRootServingItsHistory(t)

	forged := r.issueUpdated(key, "in_progress", 2)
	forgedSeq := r.publish(forged)
	testwait.Eventually(t, "a return of the forged event above the revision", func() bool {
		return len(r.lines(issueNotSettledLine, map[string]any{"stream_seq": forgedSeq})) > 0
	})
	r.requireSpecStep(key, false)

	real := r.approval(key, "spec-"+key, 1, 2, busPerson)
	r.store(real)
	published := time.Now()
	realSeq := r.publish(real)
	r.waitProcessed(real.ID)
	if took := time.Since(published); took > realEventBound {
		t.Fatalf("dispatch-%d applied %s after its notification, want within %s", real.ID, took.Round(time.Millisecond), realEventBound)
	}
	r.handled(realSeq)
	r.requireSpecStep(key, true)

	r.handled(forgedSeq)
	if r.processed(forged.ID) {
		t.Fatalf("dispatch-%d, which Dispatch does not store, has a processed_events row", forged.ID)
	}
	if lines := r.notStoredLines(dispatchSubject(key, forged.Type), forged.ID); len(lines) > 1 {
		t.Fatalf("drop lines naming dispatch-%d = %v, want at most one", forged.ID, lines)
	}
}

// giveUpDeliveries is the intake bound the give-up case sets: the third delivery, which has waited
// 1 s + 2 s of redelivery delay, is the first that reads its event by id, and the last.
const giveUpDeliveries = 3

func TestAStoredEventWhoseRevisionNeverRisesIsGivenUpAtTheBoundAndItsReplayAppliesItOnceDispatchCatchesUp(t *testing.T) {
	t.Parallel()
	r, key := gatedRootServingItsHistory(t, func(o *overrides) {
		o.editIntakeSpec = func(spec *intake.ConsumerSpec) {
			spec.GiveUpDeliveries, spec.GiveUpAfter = giveUpDeliveries, time.Nanosecond
		}
	})
	release := r.board.holdRevision(key, 1)

	stored := r.approval(key, "spec-"+key, 1, 2, busPerson)
	eventID := intake.DispatchEventID(stored.ID)
	r.store(stored)
	seq := r.publish(stored)
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the give-up line of "+eventID, func() bool {
		return len(r.lines("intake: a message was given up", map[string]any{"event_id": eventID})) > 0
	})
	r.handled(seq)

	retries := r.lines(issueNotSettledLine, map[string]any{"event_id": eventID})
	if len(retries) != giveUpDeliveries-1 {
		t.Fatalf("%s was returned to JetStream %d times before its give-up, want %d: %v", eventID, len(retries), giveUpDeliveries-1, retries)
	}
	for i, retry := range retries {
		if want := float64(time.Second << i); retry["retry_in"] != want {
			t.Fatalf("delivery %d of %s comes back in %v ns, want %v: the delay doubles from a second", i+1, eventID, retry["retry_in"], want)
		}
	}
	given := r.lines("intake: a message was given up", map[string]any{"event_id": eventID})
	if len(given) != 1 || given[0]["reason"] != string(record.GiveUpBound) || given[0]["delivered"] != float64(giveUpDeliveries) {
		t.Fatalf("give-up lines naming %s = %v, want one at the bound on delivery %d", eventID, given, giveUpDeliveries)
	}
	id, reason, closedHow, _ := r.intakeFailureOf(eventID)
	if reason != string(record.GiveUpBound) || closedHow != "" {
		t.Fatalf("the intake failure of %s is given up for %q and closed %q, want given up at the bound and open", eventID, reason, closedHow)
	}
	if reads := r.board.idReadsOf(stored.ID); len(reads) != 1 {
		t.Fatalf("the fake's reads of event %d = %v, want one, by the delivery that waited %s", stored.ID, reads, 3*time.Second)
	}
	if lines := r.notStoredLines(dispatchSubject(key, stored.Type), stored.ID); len(lines) != 0 {
		t.Fatalf("drop lines naming %s = %v, want none: Dispatch stores it", eventID, lines)
	}
	if r.processed(stored.ID) {
		t.Fatalf("%s has a processed_events row, want none before Dispatch's workflow reaches it", eventID)
	}
	r.requireSpecStep(key, false)

	if replayed := r.replayGiveUp(id); replayed.Outcome != intake.ReplayFailed || !strings.Contains(replayed.Error, "need at least 2") {
		t.Fatalf("the replay of give-up %d with the workflow at 1 = %+v, want it failed: the issue worker waits for revision 2", id, replayed)
	}
	if _, _, closedHow, _ := r.intakeFailureOf(eventID); closedHow != "" {
		t.Fatalf("the give-up of %s closed %q after a failed replay, want it open", eventID, closedHow)
	}
	r.requireSpecStep(key, false)

	release()
	if replayed := r.replayGiveUp(id); replayed.Outcome != intake.ReplayApplied {
		t.Fatalf("the replay of give-up %d with the workflow at 2 = %+v, want it applied", id, replayed)
	}
	if _, _, closedHow, closedBy := r.intakeFailureOf(eventID); closedHow != string(record.IntakeApplied) || closedBy != "operator" {
		t.Fatalf("the give-up of %s closed %q by %q, want applied by the operator", eventID, closedHow, closedBy)
	}
	r.waitProcessed(stored.ID)
	r.requireSpecStep(key, true)
}
