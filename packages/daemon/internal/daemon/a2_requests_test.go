package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func newEngineRequestFixture(t *testing.T) (*workflowRuntime, *fake.Runtime, *engineevent.WorkSessionRequestedEngine) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	sup, rt := newOutboxSupervisor(t, "test", t.TempDir())
	w := &workflowRuntime{pool: pool, dispatchProject: "TEST", records: record.NewStore(), outbox: &outbox{supervisor: sup}, log: quietLogger()}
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

func applyEngineRequestAndStart(t *testing.T, ctx context.Context, w *workflowRuntime, fact *engineevent.WorkSessionRequestedEngine) {
	t.Helper()
	if err := w.applyA2SessionRequest(ctx, fact); err != nil {
		t.Fatal(err)
	}
	if err := w.settleEngineStarts(ctx); err != nil {
		t.Fatal(err)
	}
}

func moveEngineFixtureToReview(t *testing.T, ctx context.Context, w *workflowRuntime, issue string) {
	t.Helper()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		applied, err := record.ApplyEngineIssueStatus(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST",
			Status: "needs_review", Mode: "a2", Revision: 10, RunEpoch: 2, ModeEpoch: 1, AppliedEventSeq: 10})
		if err == nil && !applied {
			t.Fatal("the fixture did not move to needs_review")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestA2StartsOnlyRequestedSessions(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassFacts), 15*time.Second)
	defer cancel()
	old := *fact
	old.RunEpoch--
	applyEngineRequestAndStart(t, ctx, w, &old)
	if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("an old-run request invoked %d launches", len(calls))
	}
	applyEngineRequestAndStart(t, ctx, w, fact)
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the current launch", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("the current request invoked %d launches, want one", len(calls))
	}
}

func TestA2RequestRetrySameIDStartsOnce(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassFacts), 15*time.Second)
	defer cancel()
	for range 2 {
		applyEngineRequestAndStart(t, ctx, w, fact)
	}
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the replayed launch", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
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
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the testing-stage worker", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
	if got := len(rt.CallsOf("Spawn")); got != 1 {
		t.Fatalf("a current request during testing started %d sessions, want one", got)
	}
}

func TestA2SequencedReportDoesNotStartAnotherSession(t *testing.T) {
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
		testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the requested worker", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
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
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the acknowledged worker", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
	if got := len(rt.CallsOf("Spawn")); got != 1 {
		t.Fatalf("the durable request started %d processes after the delivery ended, want one", got)
	}
}

func startPendingRequests(t *testing.T, w *workflowRuntime, ctx context.Context) {
	t.Helper()
	if err := w.settleEngineStarts(pg.Worker(ctx, pg.ClassFacts)); err != nil {
		t.Fatal(err)
	}
}

func TestA2AgentKeyBusyWaitsForEnd(t *testing.T) {
	t.Parallel()
	w, rt, first := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	first.Payload.AgentKey = new("builder")
	applyEngineRequestAndStart(t, ctx, w, first)
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the first keyed launch", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
	calls := rt.CallsOf("Spawn")
	if len(calls) != 1 {
		t.Fatalf("first keyed request started %d processes", len(calls))
	}
	token := calls[0].Spec.Claim
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(token))
		if err != nil || !found {
			t.Fatalf("read first attempt: found %v, error %v", found, err)
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, 1, "builder-session"); err != nil {
			return err
		}
		if _, ok, err := record.RunSessionAttempt(ctx, tx, a.ID, 1, "builder-session", w.clockNow()); err != nil || !ok {
			t.Fatalf("record first receipt: %v, %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	second := *first
	second.Payload.RequestID = "00000000-0000-4000-8000-000000000002"
	applyEngineRequestAndStart(t, ctx, w, &second)
	if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != 1 {
		t.Fatalf("a second request started while the first still held the key: %d starts", got)
	}

	withoutKey := second
	withoutKey.Payload.RequestID = "00000000-0000-4000-8000-000000000003"
	withoutKey.Payload.AgentKey = nil
	applyEngineRequestAndStart(t, ctx, w, &withoutKey)
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the unkeyed launch", func() bool { return len(rt.CallsOf("Spawn")) > 1 })
	if got := len(rt.CallsOf("Spawn")); got != 2 {
		t.Fatalf("an unrelated fresh request was held behind the key: %d spawns", got)
	}
}

func TestA2AgentKeyResumesConversation(t *testing.T) {
	t.Parallel()
	w, rt, next := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	wakeClock := newWaveClock()
	w.now = wakeClock.Now
	sup := w.outbox.supervisor
	sup.deps.Clock = wakeClock
	sup.deps.WakePace = parkedFor(wakeClock, time.Minute)
	facts, _ := attachEngineFactSink(t, w, next.IssueKey)
	const session = "original-builder-session"
	const transcript = "/sessions/original-builder-session.jsonl"
	const token claim.Token = "legion-test-test-215-previous"
	prior := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000008", Issue: next.IssueKey,
		Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: next.Payload.Role, AgentKey: "builder", Claim: string(token),
		RequestID: "00000000-0000-4000-8000-000000000007", IntentAt: w.clockNow().Add(-time.Minute)}
	if err := w.outbox.supervisor.deps.Store.PutClaim(ctx, supervise.Claim{Token: token, Issue: prior.Issue,
		Role: claim.RoleImplementer, Session: session, SessionFile: transcript,
		State: supervise.StateRetired, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, prior); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, prior.ID, 1, session); err != nil {
			return err
		}
		if _, _, err := record.RunSessionAttempt(ctx, tx, prior.ID, 1, session, prior.IntentAt); err != nil {
			return err
		}
		_, _, err := record.FinishSessionAttempt(ctx, tx, prior.ID, 1, record.SessionEnded, "voluntary", w.clockNow())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	next.Payload.AgentKey = new("builder")
	applyEngineRequestAndStart(t, ctx, w, next)
	if len(rt.CallsOf("Resume")) != 0 || len(facts) != 0 {
		t.Fatal("the resume did not park before preparing its launch")
	}
	if err := w.settleEngineStarts(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rt.CallsOf("Resume")) != 0 || len(facts) != 0 {
		t.Fatal("reconsidering the wanted attempt released the parked launch early")
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(token))
		if err == nil && (!found || a.State != record.SessionWanted || a.Cause != "") {
			t.Fatalf("the still-parked request was judged as a lost conversation: %+v", a)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the paced keyed resume", func() bool {
		if len(rt.CallsOf("Resume")) != 0 {
			return true
		}
		wakeClock.fireNext()
		return false
	})
	if len(facts) != 1 {
		t.Fatalf("one resume must reserve one session, got %d facts", len(facts))
	}
	fact := <-facts
	if fact.State != "starting" || fact.Cause != "starting" || fact.SessionID == nil || *fact.SessionID != session ||
		fact.RequestIDOfSession == nil || *fact.RequestIDOfSession != next.Payload.RequestID {
		t.Fatalf("the parked request lost its existing conversation: %+v", fact)
	}
	resumed := rt.CallsOf("Resume")
	if got := len(resumed); got != 1 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("key reuse made %d resume calls and %d fresh spawns, want one resume only", got, len(rt.CallsOf("Spawn")))
	}
	if resumed[0].Spec.ResumeSessionFile != transcript || resumed[0].Spec.ResumeSessionID != session {
		t.Fatalf("resumed %q from %q, want %q from %q", resumed[0].Spec.ResumeSessionID, resumed[0].Spec.ResumeSessionFile, session, transcript)
	}
}

func TestA2CancelEndsOnReceiptOrAtGrace(t *testing.T) {
	for _, test := range []struct {
		name, status string
		delivered    bool
	}{
		{"grace", "in_progress", false},
		{"receipt", "in_progress", true},
		{"receipt_in_needs_review", "needs_review", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			w, rt, requested := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			w.now = func() time.Time { return at }
			facts, _ := attachEngineFactSink(t, w, requested.IssueKey)
			applyEngineRequestAndStart(t, ctx, w, requested)
			testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the worker launch", func() bool { return len(rt.CallsOf("Spawn")) > 0 })
			spawns := rt.CallsOf("Spawn")
			if len(spawns) != 1 {
				t.Fatalf("worker fixture started %d processes, want one", len(spawns))
			}
			token := spawns[0].Spec.Claim
			m, release, found, err := w.outbox.supervisor.MachineOf(ctx, token)
			if err != nil || !found {
				t.Fatalf("worker claim: found %t, error %v", found, err)
			}
			defer release()
			m.Wait()
			generation := m.Claim().Generation
			session := spawns[0].Spec.Session.SessionID
			w.outbox.supervisor.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
			for _, event := range []supervise.Event{
				supervise.StreamHello{Claim: token, Generation: generation},
				supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: "/sessions/cancelled-worker.jsonl"},
				supervise.RequestReady{Claim: token, Generation: generation, Session: session},
			} {
				if err := m.Handle(ctx, event); err != nil {
					t.Fatalf("handle %T: %v", event, err)
				}
			}
			if len(facts) != 2 {
				t.Fatalf("posted %d launch facts, want a reservation and receipt", len(facts))
			}
			for _, state := range []string{"starting", "running"} {
				if fact := <-facts; fact.State != state || fact.RequestIDOfSession == nil || *fact.RequestIDOfSession != requested.Payload.RequestID {
					t.Fatalf("expected %s for the exact request, got %+v", state, fact)
				}
			}
			retries := make(engineDeliveryRetries)
			if err := w.deliverEngineFirstTurns(ctx, retries); err != nil {
				t.Fatal(err)
			}
			if test.status == "needs_review" {
				moveEngineFixtureToReview(t, ctx, w, requested.IssueKey)
			}
			apply := func(kind string, seq int) {
				t.Helper()
				wire := fmt.Appendf(nil, `{"type":%q,"event_id":"dispatch-%d","event_seq":%d,"issue_key":%q,"project":"TEST","revision":%d,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":%q,"payload":{"request_id":%q,"record_revision":1}}`,
					kind, seq, seq, requested.IssueKey, seq, at.Format(time.RFC3339Nano), requested.Payload.RequestID)
				if _, err := applyEngineFeedEvent(ctx, w.pool, "TEST", wire); err != nil {
					t.Fatal(err)
				}
			}
			settle := func() *time.Time {
				t.Helper()
				due, err := w.engineWaitPass(ctx, retries)
				if err != nil {
					t.Fatal(err)
				}
				return due
			}
			apply("work.session_cancelled", 11)
			deadline := settle()
			if stopped := len(rt.CallsOf("Release")); stopped != 0 || deadline == nil || !deadline.After(at) {
				t.Fatalf("before receipt, releases %d, grace deadline %v", stopped, deadline)
			}
			if test.delivered {
				at = at.Add(time.Millisecond)
				apply("work.session_cancel_delivered", 12)
			} else {
				at = *deadline
			}
			settle()
			apply("work.session_cancelled", 11)
			settle()
			if releases := rt.CallsOf("Release"); len(releases) != 1 || releases[0].Released.Claim != token {
				t.Fatalf("the request's worker must be released exactly once: %+v", releases)
			}
			if len(facts) != 1 {
				t.Fatalf("posted %d terminal facts for one cancellation", len(facts))
			}
			fact := <-facts
			if fact.State != "ended" || fact.Cause != "cancelled" || fact.RequestIDOfSession == nil ||
				*fact.RequestIDOfSession != requested.Payload.RequestID {
				t.Fatalf("wrong terminal fact for the cancelled request: %+v", fact)
			}
		})
	}
}

func TestA2CancelDisarmsParkedStart(t *testing.T) {
	w, rt, req := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	clock := newWaveClock()
	w.now = clock.Now
	sup := w.outbox.supervisor
	sup.deps.Clock = clock
	sup.deps.WakePace = parkedFor(clock, time.Minute)
	facts, _ := attachEngineFactSink(t, w, req.IssueKey)
	if err := w.applyA2SessionRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	var attempt record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempts, err := record.ReadyEngineStarts(ctx, tx, w.dispatchProject)
		if err == nil {
			if len(attempts) != 1 || attempts[0].LaunchGeneration != 0 {
				t.Fatalf("need an unlaunched request, got %+v", attempts)
			}
			attempt = attempts[0]
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.settleEngineStarts(ctx); err != nil {
		t.Fatal(err)
	}
	m, release, found, err := sup.MachineOf(ctx, claim.Token(attempt.Claim))
	if err != nil || !found {
		t.Fatalf("parked worker: found %t, error %v", found, err)
	}
	defer release()
	if len(facts) != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatal("the start did not park before launch preparation")
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.ScheduleEngineCancellation(ctx, tx, attempt.Issue, attempt.RequestID, attempt.RunEpoch, attempt.ModeEpoch, clock.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.settleEngineCancellations(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the cancelled start to stand down", func() bool {
		clock.fireNext()
		c := m.Claim()
		return c.State == supervise.StateRetired || c.Budgets.LaunchFailures > 0 || len(rt.CallsOf("Spawn")) != 0
	})
	c := m.Claim()
	if c.State != supervise.StateRetired || c.Budgets.LaunchFailures != 0 || len(rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the cancelled start remained armed: state %s, failures %d, spawns %d", c.State, c.Budgets.LaunchFailures, len(rt.CallsOf("Spawn")))
	}
	if len(facts) != 1 {
		t.Fatalf("the parked cancellation posted %d facts, want one", len(facts))
	}
	if fact := <-facts; fact.State != "ended" || fact.Cause != "cancelled" || fact.SessionAttempt != attempt.ID {
		t.Fatalf("wrong terminal fact for the parked request: %+v", fact)
	}
}
