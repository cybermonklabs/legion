package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func newEngineRequestFixture(t *testing.T) (*workflowRuntime, *fake.Runtime, *engineevent.WorkSessionRequestedEngine) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	sup, rt := newOutboxSupervisor(t, "test", t.TempDir())
	w := &workflowRuntime{pool: pool, dispatchProject: "TEST", records: record.NewStore(), outbox: &outbox{supervisor: sup}, log: quietLogger()}
	w.outbox.pool, w.outbox.records = pool, w.records
	w.outbox.now, w.outbox.log = w.clockNow, w.log
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: "TEST-215", Project: "TEST", Status: "in_progress", Revision: 10,
			RunEpoch: 2, Mode: "a2", ModeEpoch: 1, Legion: true, AppliedEventSeq: 9})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fact := &engineevent.WorkSessionRequestedEngine{Project: "TEST", IssueKey: "TEST-215", RunEpoch: 2, Mode: "a2", ModeEpoch: 1, Revision: 10}
	fact.Payload.RequestID = "00000000-0000-4000-8000-000000000001"
	fact.Payload.RuntimeHandle = "rh_00000000-0000-4000-8000-000000000009"
	fact.Payload.Role = "implementer"
	return w, rt, fact
}

func TestA2DropsAnOldRunRequest(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	old := *fact
	old.RunEpoch--
	if err := w.applyA2SessionRequest(ctx, &old); err != nil {
		t.Fatal(err)
	}
	startPendingRequests(t, w, ctx)
	if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("an old-run request invoked %d launches", len(calls))
	}
	if err := w.applyA2SessionRequest(ctx, fact); err != nil {
		t.Fatal(err)
	}
	startPendingRequests(t, w, ctx)
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("the current request invoked %d launches, want one", len(calls))
	}
}

func TestA2RequestRetrySameIDStartsOnce(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for range 2 {
		if err := w.applyA2SessionRequest(ctx, fact); err != nil {
			t.Fatal(err)
		}
		startPendingRequests(t, w, ctx)
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("two deliveries of a request invoked %d launches, want one", len(calls))
	}
}

func TestA2RequestStartsInAWorkingDisplayStage(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.ApplyEngineIssueStatus(ctx, tx, record.EngineIssue{
			IssueKey: fact.IssueKey, Project: fact.Project, Status: "testing", Revision: 11, AppliedEventSeq: 10,
			Mode: fact.Mode, RunEpoch: fact.RunEpoch, ModeEpoch: fact.ModeEpoch,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.applyA2SessionRequest(ctx, fact); err != nil {
		t.Fatal(err)
	}
	startPendingRequests(t, w, ctx)
	if got := len(rt.CallsOf("Spawn")); got != 1 {
		t.Fatalf("a current request during testing started %d sessions, want one", got)
	}
}

func TestA2StartsOnlyRequestedSessions(t *testing.T) {
	t.Parallel()
	w, rt, request := newEngineRequestFixture(t)
	request.Type = engineevent.EngineEventWorkSessionRequested
	request.EventID = "evt-request"
	request.EventSeq = 10
	request.CommittedAt = w.clockNow().UTC().Format(time.RFC3339Nano)
	report := engineevent.WorkReportRecordedEngine{
		EventID: "evt-report", EventSeq: 11, Type: engineevent.EngineEventWorkReportRecorded,
		IssueKey: request.IssueKey, Project: request.Project, Revision: 11, RunEpoch: request.RunEpoch,
		Mode: request.Mode, ModeEpoch: request.ModeEpoch, CommittedAt: request.CommittedAt,
	}
	report.Payload.RequestID = request.Payload.RequestID
	report.Payload.SessionAttempt = new("00000000-0000-4000-8000-000000000002")
	report.Payload.Outcome, report.Payload.WorkRound = "pass", 1
	for _, event := range []any{request, report} {
		wire, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.applySequencedEngineEvent(pg.Worker(t.Context(), pg.ClassFacts), wire); err != nil {
			t.Fatal(err)
		}
		startPendingRequests(t, w, t.Context())
		if spawned := len(rt.CallsOf("Spawn")); spawned != 1 {
			t.Fatalf("after %T, started %d processes; only the requested worker should start", event, spawned)
		}
	}
}

func TestEngineRequestIntakeDoesNotRunTheLaunch(t *testing.T) {
	t.Parallel()
	w, rt, request := newEngineRequestFixture(t)
	delivery, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := w.applyA2SessionRequest(delivery, request); err != nil {
		t.Fatal(err)
	}
	if got := len(rt.CallsOf("Spawn")); got != 0 {
		t.Fatalf("the feed started %d processes before returning its delivery acknowledgement", got)
	}
	cancel()
	startPendingRequests(t, w, t.Context())
	if got := len(rt.CallsOf("Spawn")); got != 1 {
		t.Fatalf("the durable request started %d processes after the delivery ended, want one", got)
	}
}

func startPendingRequests(t *testing.T, w *workflowRuntime, ctx context.Context) {
	t.Helper()
	if err := w.startEngineRequests(pg.Worker(ctx, pg.ClassSupervise)); err != nil {
		t.Fatal(err)
	}
}
