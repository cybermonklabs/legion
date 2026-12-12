package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestWorkerEventOutboxPublishesOnWorkerSubject(t *testing.T) {
	t.Parallel()
	publisher := &outboxPublisher{}
	runner := &outbox{project: "legion", notices: publisher}
	payload := record.WorkerEvent{Project: "LEGION", Run: stateTestRun, At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Events: []record.WorkerEventItem{{Kind: "end", Issue: "LEGION-1", Role: "implementer", Session: "session-1"}}}
	row, err := record.NewOutboxRow("LEGION", payload, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 42
	if err := runner.run(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	sent := publisher.publishes()
	if len(sent) != 1 || sent[0].topic != "notifications.legion.legion.worker" || sent[0].key != record.OutboxKey(42) || !reflect.DeepEqual(sent[0].payload, payload) {
		t.Fatalf("worker publishes = %#v, want the event on the worker subject with the row key", sent)
	}
}

func TestWorkerEventQueuesOnTheProjectsOutbox(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	w := &workflowRuntime{records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	ctx := context.Background()
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerEvent(ctx, tx, supervise.WorkerEvent{Kind: "end", Issue: "LEGION-1", Role: "implementer", Session: "session-1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var row record.OutboxRow
	if err := r.pool.QueryRow(ctx, `select id, kind, issue, payload from outbox where kind = 'worker_event'`).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.run(ctx, row); err != nil {
		t.Fatal(err)
	}
	sent := r.publisher.publishes()
	if len(sent) != 1 || sent[0].topic != "notifications.legion.legion.worker" {
		t.Fatalf("worker messages = %#v", sent)
	}
}

func TestWorkerEventRecordingKeepsTheReleaseBound(t *testing.T) {
	t.Parallel()
	base := time.Now()
	st := &store.Store{}
	runner := &outbox{now: func() time.Time { return base.Add(workflow.WakeHeldForRelease) }, supervisor: &supervisor{store: st}}
	decision := store.ReleaseDecision{MarkedAt: base}
	if !runner.recordGivenUp(decision) {
		t.Fatal("control: release without worker events should give up at the bound")
	}
	st.PublishWorkerEvents("LEGION", nil, nil)
	if !runner.recordGivenUp(decision) {
		t.Fatal("worker event recording changed the release bound")
	}
}
