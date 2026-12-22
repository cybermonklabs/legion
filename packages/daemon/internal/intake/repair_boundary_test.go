package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An old event republished after a stream restore is not the end of the Dispatch log's lost range:
// the end is read from the stream time of the first message the restored stream holds, not from
// that message's creation time. Event 1, the checkpoint's, was created two hours before the
// checkpoint and is out of the window; event 2, created now, is repaired once.
func TestRestoredStreamRepublishedOldEventStillRepairsTheLog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newLossRig(t)
	now := time.Now()
	old := r.h.put(1, "CAPTURE-3", r.h.issueEvent(1, "CAPTURE-3", now.Add(-2*time.Hour)))
	r.h.put(2, "CAPTURE-3", r.h.issueEvent(2, "CAPTURE-3", now))
	consumers := r.open(t)
	publish(t, r.js, issueSubject("CAPTURE-3"), old)
	gap := record.IntakeEpoch{Consumer: r.name, StartSeq: 1, CheckpointDispatchID: 1, CheckpointTime: now.Add(-time.Minute), Filters: []string{"notifications.dispatch.issue.>"},
		Gap: &record.IntakeGap{From: 2, To: 2, Reason: record.IntakeGapStreamRestored, Filters: []string{"notifications.dispatch.issue.>"}}}
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, ok := fact.(DispatchIssue); !ok {
			t.Fatalf("repaired fact = %T, want DispatchIssue", fact)
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('repaired')`)
		return Result{}, err
	})
	if _, err := consumers.repairDispatch(ctx, gap, &repairProgress{}, []Handler{handler}); err != nil {
		t.Fatalf("repair after restored stream: %v", err)
	}
	if got := writeCount(t, r.pool); got != 1 {
		t.Fatalf("repaired %d events, want the missing event once", got)
	}
}

// A retained message excluded by the new filters still needs repair under the lost filters.
func TestRepairBoundaryUsesNewFiltersButRoutesByLostFilters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newLossRig(t)
	projectEvent := json.RawMessage(`{"id":2,"project":"OTH","seq":1,"type":"project.updated","created_at":"` + nowStamp() + `","payload":{}}`)
	r.h.put(2, "", projectEvent)
	next := r.h.make(3, "CAPTURE-3")
	consumers := r.open(t)
	publish(t, r.js, projectEventSubject("OTH", "project.updated"), envelopeJSON(t, "dispatch-2", "dispatch", string(projectEvent)))
	publish(t, r.js, issueSubject("CAPTURE-3"), next)
	issueFilter := "notifications.dispatch.issue.>"
	gap := record.IntakeEpoch{Consumer: r.name, StartSeq: 1, CheckpointDispatchID: 1, Filters: []string{issueFilter},
		Gap: &record.IntakeGap{From: 2, To: 2, Reason: record.IntakeGapRetention, Filters: []string{issueFilter, projectEventSubject("OTH", "project.updated")}}}
	// The retained issue event is within the repair's reorder window, so the repair applies it too,
	// and its stream delivery is then a duplicate (repairDispatch).
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		mark := "issue"
		if _, ok := fact.(ProjectUpdated); ok {
			mark = "project"
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, mark)
		return Result{}, err
	})
	if _, err := consumers.repairDispatch(ctx, gap, &repairProgress{}, []Handler{handler}); err != nil {
		t.Fatalf("repair with changed filters: %v", err)
	}
	if got := writeHandlers(t, r.pool); !slices.Contains(got, "project") {
		t.Fatalf("repaired %v, want the old-filter project update applied", got)
	}
}

// A restart keeps the failed deliveries counted before it when applying the give-up bound.
func TestRepairGiveUpKeepsAttemptsAcrossRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	js, _ := testJetStream(t)
	feed := capturedFeed(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = feed.read
	spec.GiveUpDeliveries = 3
	spec.GiveUpAfter = time.Second
	spec.NakDelay, spec.NakDelayCap = time.Millisecond, time.Millisecond
	now := time.Now().UTC().Truncate(time.Microsecond)
	spec.Clock = clocktest.New(now)
	feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 2)
	raw, found, err := feed.read(ctx, "CAPTURE-3", 2)
	if err != nil || !found {
		t.Fatalf("read event: found=%t err=%v", found, err)
	}
	var event repairEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	message := record.IntakeMessage{Project: spec.Project, Consumer: dispatchConsumerName(spec.Project), Origin: record.IntakeOriginRepair,
		Subject: "dispatch-log:2", StreamSeq: 2, StoredAt: event.CreatedAt, Payload: raw, EventSource: "dispatch", EventID: "dispatch-2"}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record.NewStore().NoteFailure(ctx, tx, message, 2, "earlier failure", now.Add(-2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	calls := 0
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		calls++
		return Result{}, errors.New("still failing")
	})
	// A repair that never gives the event up retries it forever, so the call is bounded: it then
	// answers the context's error instead of hanging the package to its timeout.
	repairCtx, cancel := context.WithTimeout(ctx, testwait.Bounded(t, 30*time.Second, 30*time.Second))
	defer cancel()
	outcome, err := consumers.repairDispatchEvent(repairCtx, message.Consumer, repairItemOf(spec, event, raw), []Handler{handler})
	if err != nil || outcome != repairGivenUp {
		t.Fatalf("repair = %v, %v after %d handler runs; want the event given up", outcome, err, calls)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want one: the earlier two failed deliveries count toward the bound", calls)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	records, err := record.NewStore().IntakeRecords(ctx, tx)
	if err != nil || len(records) != 1 || records[0].GiveUpReason != record.GiveUpBound || records[0].Deliveries != 3 {
		t.Fatalf("repair records = %+v, err=%v; want one bound give-up at delivery 3", records, err)
	}
}
