package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// An old event republished after a stream restore is not the end of the Dispatch log's lost range.
func TestRestoredStreamRepublishedOldEventStillRepairsTheLog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, _ := testJetStream(t)
	feed := capturedFeed(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = feed.read
	old := feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 1)
	feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 2)
	missing, found, err := feed.read(ctx, "CAPTURE-3", 2)
	if err != nil || !found {
		t.Fatalf("read the missing Dispatch event: found=%t err=%v", found, err)
	}
	spec.ReadDispatchLog = func(_ context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if after == 1 && limit == repairPage {
			return []json.RawMessage{missing}, nil
		}
		return []json.RawMessage{}, nil
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", old)
	gap := record.IntakeEpoch{Consumer: dispatchConsumerName(spec.Project), StartSeq: 1, CheckpointDispatchID: 1, FloorDispatchID: 1, Filters: []string{"notifications.dispatch.issue.>"},
		Gap: &record.IntakeGap{From: 2, To: 2, Reason: record.IntakeGapStreamRestored, Filters: []string{"notifications.dispatch.issue.>"}}}
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, ok := fact.(DispatchIssue); !ok {
			t.Fatalf("repaired fact = %T, want DispatchIssue", fact)
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('repaired')`)
		return Result{}, err
	})
	if _, err := consumers.repairDispatch(ctx, gap, []Handler{handler}); err != nil {
		t.Fatalf("repair after restored stream: %v", err)
	}
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("repaired %d events, want the missing event once", got)
	}
}

// A retained message excluded by the new filters still needs repair under the lost filters.
func TestRepairBoundaryUsesNewFiltersButRoutesByLostFilters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, _ := testJetStream(t)
	feed := capturedFeed(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = feed.read
	projectEvent := json.RawMessage(`{"id":2,"project":"OTH","seq":1,"type":"project.updated","created_at":"2026-09-23T00:45:37.517455Z","payload":{}}`)
	next := feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 3)
	issueEvent, found, err := feed.read(ctx, "CAPTURE-3", 3)
	if err != nil || !found {
		t.Fatalf("read the retained issue event: found=%t err=%v", found, err)
	}
	spec.ReadDispatchLog = func(_ context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if after != 1 || limit != repairPage {
			t.Fatalf("event log request after=%d limit=%d, want 1 and %d", after, limit, repairPage)
		}
		return []json.RawMessage{projectEvent, issueEvent}, nil
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	publish(t, js, projectUpdatedSubject("OTH"), envelopeJSON(t, "dispatch-2", "dispatch", string(projectEvent)))
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", next)
	issueFilter := "notifications.dispatch.issue.>"
	gap := record.IntakeEpoch{Consumer: dispatchConsumerName(spec.Project), StartSeq: 1, CheckpointDispatchID: 1, FloorDispatchID: 1, Filters: []string{issueFilter},
		Gap: &record.IntakeGap{From: 2, To: 2, Reason: record.IntakeGapRetention, Filters: []string{issueFilter, projectUpdatedSubject("OTH")}}}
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
	if _, err := consumers.repairDispatch(ctx, gap, []Handler{handler}); err != nil {
		t.Fatalf("repair with changed filters: %v", err)
	}
	if got := writeHandlers(t, pool); !slices.Contains(got, "project") {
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
	spec.Now = func() time.Time { return now }
	feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 2)
	raw, found, err := feed.read(ctx, "CAPTURE-3", 2)
	if err != nil || !found {
		t.Fatalf("read event: found=%t err=%v", found, err)
	}
	var event repairEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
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
	if _, err := consumers.repairDispatchEvent(ctx, message.Consumer, event, raw, []Handler{handler}); err != nil {
		t.Fatalf("repair: %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want one: the earlier two failed deliveries count toward the bound", calls)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	records, err := record.NewStore().IntakeRecords(ctx, tx)
	if err != nil || len(records) != 1 || records[0].GiveUpReason != record.GiveUpBound || records[0].Deliveries != 3 {
		t.Fatalf("repair records = %+v, err=%v; want one bound give-up at delivery 3", records, err)
	}
}
