package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestA2KeyedRequestsDoNotResumeAnEarlierEpoch(t *testing.T) {
	for _, prior := range []struct {
		name      string
		run, mode int64
	}{{"earlier_run", 1, 1}, {"earlier_mode", 2, 0}} {
		t.Run(prior.name, func(t *testing.T) {
			w, rt, request := newEngineRequestFixture(t)
			attachEngineFactSink(t, w, request.IssueKey)
			wireEngineRequestHooks(w)
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			const oldToken claim.Token = "legion-test-test-215-old"
			const oldSession = "old-epoch-conversation"
			if err := w.outbox.supervisor.deps.Store.PutClaim(ctx, supervise.Claim{Token: oldToken, Issue: request.IssueKey,
				Role: claim.RoleImplementer, Session: oldSession, SessionFile: "/sessions/old-epoch-conversation.jsonl",
				State: supervise.StateRetired, Generation: 1}); err != nil {
				t.Fatal(err)
			}
			at := w.clockNow().Add(-time.Minute)
			const oldAttempt = "00000000-0000-4000-8000-000000000031"
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				a := record.SessionAttempt{ID: oldAttempt, Issue: request.IssueKey, Role: request.Payload.Role,
					AgentKey: "builder", RunEpoch: prior.run, ModeEpoch: prior.mode, Revision: 9, Claim: string(oldToken),
					RequestID: "00000000-0000-4000-8000-000000000032", IntentAt: at}
				if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, 1, oldSession); err != nil {
					return err
				}
				if _, _, err := record.RunSessionAttempt(ctx, tx, a.ID, 1, oldSession, at); err != nil {
					return err
				}
				_, _, err := record.FinishSessionAttempt(ctx, tx, a.ID, 1, record.SessionEnded, "voluntary", at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			request.Payload.AgentKey = new("builder")
			applyEngineRequestAndStart(t, ctx, w, request)
			testwait.Eventually(t, "the new epoch's launch", func() bool {
				return len(rt.CallsOf("Spawn"))+len(rt.CallsOf("Resume")) != 0
			})
			spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume")
			if len(spawns) != 1 || len(resumes) != 0 {
				t.Fatalf("an earlier epoch's conversation reached the new epoch: %d fresh starts and %d resumes", len(spawns), len(resumes))
			}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				a, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(spawns[0].Spec.Claim))
				if err == nil && (!found || a.Cause != "") {
					t.Fatalf("the new request should not report a lost conversation: %+v", a)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestA2SlowStartDoesNotBlockOtherCancellationAndWait(t *testing.T) {
	w, rt, request := newEngineRequestFixture(t)
	_, turns := attachEngineFactSink(t, w, request.IssueKey)
	wireEngineRequestHooks(w)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	started, unblock, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	pass := make(chan error, 1)
	rt.OnSpawn = func(ctx context.Context) error {
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-unblock:
			return nil
		}
	}
	if err := w.applyA2SessionRequest(ctx, request); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(finished)
		_, err := w.engineWaitPass(pg.Worker(t.Context(), pg.ClassFacts), make(engineDeliveryRetries))
		pass <- err
	}()
	t.Cleanup(func() {
		close(unblock)
		<-finished
	})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the slow launch did not enter the runtime")
	}
	at := w.clockNow()
	const cancelled = "00000000-0000-4000-8000-000000000040"
	const waiting = "00000000-0000-4000-8000-000000000041"
	const toCancel = "00000000-0000-4000-8000-000000000042"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, a := range []record.SessionAttempt{
			{ID: cancelled, Role: "tester", RequestID: toCancel, Claim: "legion-test-test-215-tester", SessionID: "cancelled-session"},
			{ID: waiting, Role: "architect", Claim: "legion-test-test-215-architect", SessionID: "waiting-session"},
		} {
			a.Issue, a.Revision, a.RunEpoch, a.ModeEpoch, a.IntentAt = request.IssueKey, 10, 2, 1, at
			if _, _, err := record.WantSessionAttempt(ctx, tx, a); err != nil {
				return err
			}
			if _, _, err := record.StartSessionAttempt(ctx, tx, a.ID, 1, a.SessionID); err != nil {
				return err
			}
			if _, _, err := record.RunSessionAttempt(ctx, tx, a.ID, 1, a.SessionID, at); err != nil {
				return err
			}
		}
		wait := record.EngineWait{ID: "due-wait", Issue: request.IssueKey, SessionID: "waiting-session",
			WaitingOn: "deadline", DeclaredAt: at.Add(-time.Minute), Deadline: at}
		if _, ok, err := record.DeclareEngineWait(ctx, tx, "legion-test-test-215-architect", wait); err != nil || !ok {
			t.Fatalf("could not declare the due wait: %v", err)
		}
		if err := record.MarkEngineWaitFact(ctx, tx, record.EngineWaitKey{AttemptID: waiting, WaitID: wait.ID}, at); err != nil {
			return err
		}
		return record.ScheduleEngineCancellation(ctx, tx, request.IssueKey, toCancel, 2, 1, at)
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-pass:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the slow start blocked the engine wait pass")
	}
	if _, err := w.engineWaitPass(ctx, make(engineDeliveryRetries)); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a, found, err := record.ReadSessionAttempt(ctx, tx, cancelled)
		if err == nil && (!found || a.State != record.SessionEnded || a.Cause != "cancelled") {
			t.Fatalf("the cancellation was blocked by a different launch: %+v", a)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-turns:
		if got.Session != "waiting-session" || got.Key != "engine-wait:"+waiting+":due-wait" {
			t.Fatalf("wake did not reach the waiting session: %+v", got)
		}
	default:
		t.Fatal("the due wait was blocked by a different launch")
	}
}
