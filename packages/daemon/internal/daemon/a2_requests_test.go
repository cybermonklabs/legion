package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newEngineRequestFixture(t *testing.T) (*workflowRuntime, *fake.Runtime, *engineevent.WorkSessionRequestedEngine) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	sup, rt := newOutboxSupervisor(t, "test", t.TempDir())
	w := &workflowRuntime{pool: pool, dispatchProject: "TEST", records: record.NewStore(), outbox: &outbox{supervisor: sup}, log: quietLogger()}
	w.outbox.pool, w.outbox.records = pool, w.records
	w.outbox.dispatchProject, w.outbox.log, w.outbox.now = w.dispatchProject, w.log, w.clockNow
	w.engineFacts = sessionFactWriter(func(context.Context, string, engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
		return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
	})
	sup.deps.EngineSpecs = specs{}
	w.attachEngineSessionHooks(&sup.deps)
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

func TestA2DropsOldRequests(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		age  func(*engineevent.WorkSessionRequestedEngine)
	}{
		{"run", func(r *engineevent.WorkSessionRequestedEngine) { r.RunEpoch-- }},
		{"mode", func(r *engineevent.WorkSessionRequestedEngine) { r.ModeEpoch-- }},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, rt, fact := newEngineRequestFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			old := *fact
			row.age(&old)
			if err := w.applyA2SessionRequest(ctx, &old); err != nil {
				t.Fatal(err)
			}
			startPendingRequests(t, w, ctx)
			if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
				t.Fatalf("an old-%s request invoked %d launches", row.name, len(calls))
			}
			if err := w.applyA2SessionRequest(ctx, fact); err != nil {
				t.Fatal(err)
			}
			startPendingRequests(t, w, ctx)
			if calls := rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.Session.RequestID != fact.Payload.RequestID {
				t.Fatalf("the current %s did not launch the request the old %s was refused: %+v", row.name, row.name, calls)
			}
		})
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
	apply := func(event any) {
		t.Helper()
		wire, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.applySequencedEngineEvent(pg.Worker(t.Context(), pg.ClassFacts), wire); err != nil {
			t.Fatal(err)
		}
		startPendingRequests(t, w, t.Context())
	}
	apply(request)
	calls := rt.CallsOf("Spawn")
	if len(calls) != 1 {
		t.Fatalf("request started %d processes, want one", len(calls))
	}
	spec := calls[0].Spec
	start := spec.Session
	if start.Mode != "a2" || start.SessionID == "" || start.AttemptID == "" ||
		start.RequestID != request.Payload.RequestID || start.RuntimeHandle != request.Payload.RuntimeHandle {
		t.Fatalf("the launch did not carry the A2 attempt and handle: %+v", start)
	}
	m, ok := w.outbox.supervisor.Machine(spec.Claim)
	if !ok {
		t.Fatal("the requested worker has no supervisor")
	}
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	if err := m.Handle(ctx, supervise.RequestRegister{Claim: spec.Claim, Generation: spec.Generation,
		Session: start.SessionID, SessionFile: t.TempDir() + "/session.jsonl", PluginContract: 24}); err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestReady{Claim: spec.Claim, Generation: spec.Generation, Session: start.SessionID}); err != nil {
		t.Fatal(err)
	}
	report := engineevent.WorkReportRecordedEngine{
		EventID: "evt-report", EventSeq: 11, Type: engineevent.EngineEventWorkReportRecorded,
		IssueKey: request.IssueKey, Project: request.Project, Revision: 11, RunEpoch: request.RunEpoch,
		Mode: request.Mode, ModeEpoch: request.ModeEpoch, CommittedAt: request.CommittedAt,
	}
	report.Payload.RequestID = request.Payload.RequestID
	report.Payload.SessionAttempt = &start.AttemptID
	report.Payload.Outcome, report.Payload.WorkRound = "pass", 1
	apply(report)
	if spawned := len(rt.CallsOf("Spawn")); spawned != 1 {
		t.Fatalf("a worker's pass report started a successor without a request: now %d launches", spawned)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempts, err := record.ReadEngineAttemptState(ctx, tx, request.Project)
		if err == nil && (len(attempts) != 1 || attempts[0].AttemptID != start.AttemptID ||
			attempts[0].State != record.SessionRunning || attempts[0].SessionID != start.SessionID) {
			t.Fatalf("the report did not leave exactly the requested running attempt: %+v", attempts)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	next := *request
	next.EventID, next.EventSeq, next.Revision = "evt-next-request", 12, 12
	next.Payload.RequestID = "00000000-0000-4000-8000-000000000002"
	next.Payload.RuntimeHandle = "rh_00000000-0000-4000-8000-000000000010"
	next.Payload.Role = "tester"
	apply(&next)
	if calls := rt.CallsOf("Spawn"); len(calls) != 2 || calls[1].Spec.Session.RequestID != next.Payload.RequestID {
		t.Fatalf("the explicit successor request did not launch its own worker: %+v", calls)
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

func TestEngineRequestedStartReportsClaimCreationExhaustion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		failures int
	}{
		{"transient", 2},
		{"exhausted", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			claims := w.outbox.supervisor.deps.Store.(*outboxClaimStore)
			refusal := errors.New("claim store cannot admit this request")
			if err := w.applyA2SessionRequest(ctx, request); err != nil {
				t.Fatal(err)
			}
			var attemptID string
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				attempts, err := record.PendingEngineRequestedStarts(ctx, tx, request.Project)
				if err == nil && len(attempts) != 1 {
					t.Fatalf("queued before claim creation: %+v", attempts)
				}
				if err == nil {
					attemptID = attempts[0].ID
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			claims.refuse(refusal)
			failures := make(map[string]int)
			for range row.failures {
				err := w.startEngineRequests(ctx, failures)
				if err != nil && !errors.Is(err, refusal) {
					t.Fatal(err)
				}
			}
			claims.refuse(nil)
			if err := w.startEngineRequests(ctx, failures); err != nil {
				t.Fatal(err)
			}
			attempt := readLifecycleAttempt(t, ctx, w, attemptID)
			if row.name == "transient" {
				if spawned := rt.CallsOf("Spawn"); len(spawned) != 1 || spawned[0].Spec.Session.AttemptID != attemptID ||
					attempt.State != record.SessionStarting {
					t.Fatalf("a transient create error prevented the requested launch: calls %+v, attempt %+v", spawned, attempt)
				}
				return
			}
			if spawned := rt.CallsOf("Spawn"); len(spawned) != 0 || attempt.State != record.SessionFailed ||
				attempt.Cause != "start_timeout" || attempt.RequestID != request.Payload.RequestID || attempt.EndedAt == nil {
				t.Fatalf("repeated create errors did not end the exact request: calls %+v, attempt %+v", spawned, attempt)
			}
		})
	}
}

func TestA2DoneStopsOnlySessionsFromTheCommittedModeAndRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mode, status    string
		runChange, modeChange int64
		stop                  bool
	}{
		{name: "done", mode: "a2", status: "done", stop: true},
		{name: "a1", mode: "a1", status: "done", modeChange: 1},
		{name: "different_run", mode: "a2", status: "done", runChange: 1},
		{name: "working", mode: "a2", status: "testing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			if err := w.applyA2SessionRequest(ctx, request); err != nil {
				t.Fatal(err)
			}
			startPendingRequests(t, w, ctx)
			calls := rt.CallsOf("Spawn")
			if len(calls) != 1 {
				t.Fatalf("the request launched %d processes, want one", len(calls))
			}
			spec := calls[0].Spec
			m, found := w.outbox.supervisor.Machine(spec.Claim)
			if !found {
				t.Fatal("the launched process has no machine")
			}
			loc := m.Claim().Locator
			if loc == nil {
				t.Fatal("the running process has no locator")
			}
			if err := m.Handle(ctx, supervise.RequestRegister{Claim: spec.Claim, Generation: spec.Generation,
				Session: spec.Session.SessionID, SessionFile: t.TempDir() + "/session.jsonl", PluginContract: 24}); err != nil {
				t.Fatal(err)
			}
			if err := m.Handle(ctx, supervise.RequestReady{Claim: spec.Claim, Generation: spec.Generation, Session: spec.Session.SessionID}); err != nil {
				t.Fatal(err)
			}
			wire := fmt.Sprintf(`{"event_id":"closed","event_seq":11,"type":"issue.status_changed","issue_key":%q,"project":%q,"revision":11,"run_epoch":%d,"mode":%q,"mode_epoch":%d,"committed_at":%q,"payload":{"new_status":%q}}`,
				request.IssueKey, request.Project, request.RunEpoch+row.runChange, row.mode, request.ModeEpoch+row.modeChange,
				time.Now().UTC().Format(time.RFC3339Nano), row.status)
			if err := w.applySequencedEngineEvent(ctx, []byte(wire)); err != nil {
				t.Fatal(err)
			}
			startPendingRequests(t, w, ctx)
			releases := rt.CallsOf("Release")
			attempt := readLifecycleAttempt(t, ctx, w, spec.Session.AttemptID)
			if !row.stop {
				if len(releases) != 0 || m.Claim().State != supervise.StateReady || attempt.State != record.SessionRunning {
					t.Fatalf("the status is not done in this process's mode/run: releases %+v, attempt %+v, claim %s", releases, attempt, m.Claim().State)
				}
				return
			}
			if len(releases) != 1 || releases[0].Released.Claim != spec.Claim || releases[0].Released.Locator == nil ||
				releases[0].Released.Locator.Incarnation != loc.Incarnation || m.Claim().State != supervise.StateRetired ||
				attempt.State != record.SessionEnded || attempt.Cause != "cancelled" {
				t.Fatalf("done did not end the exact A2 process and attempt: releases %+v, attempt %+v, claim %s", releases, attempt, m.Claim().State)
			}
		})
	}
}

func startPendingRequests(t *testing.T, w *workflowRuntime, ctx context.Context) {
	t.Helper()
	if err := w.startEngineRequests(pg.Worker(ctx, pg.ClassSupervise), make(map[string]int)); err != nil {
		t.Fatal(err)
	}
}
