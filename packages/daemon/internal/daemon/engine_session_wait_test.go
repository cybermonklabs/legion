package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineWaitOrderSessionFact(t *testing.T) {
	const (
		issue     = "TEST-215"
		owner     = "00000000-0000-4000-8000-000000000030"
		request   = "00000000-0000-4000-8000-000000000031"
		other     = "00000000-0000-4000-8000-000000000032"
		merger    = "00000000-0000-4000-8000-000000000033"
		successor = "00000000-0000-4000-8000-000000000034"
	)
	type session struct {
		w     *workflowRuntime
		ctx   context.Context
		at    time.Time
		wait  record.EngineWait
		key   record.EngineWaitKey
		state string
	}
	transact := func(t *testing.T, s *session, fn func(context.Context, pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(s.ctx, s.w.pool, fn); err != nil {
			t.Fatal(err)
		}
	}
	want := func(t *testing.T, s *session, id, req, factIssue string, epoch int64) {
		t.Helper()
		transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: id, Issue: factIssue, Revision: 10, RunEpoch: epoch,
				ModeEpoch: 1, Role: "merger", RequestID: req, Claim: "legion-test-merger-" + id, IntentAt: s.at})
			return err
		})
	}
	start := func(t *testing.T, s *session, id string) {
		t.Helper()
		transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := record.StartSessionAttempt(ctx, tx, id, 1, "merger-"+id)
			return err
		})
	}
	run := func(t *testing.T, s *session, id string) {
		t.Helper()
		transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
			_, ok, err := record.RunSessionAttempt(ctx, tx, id, 1, "merger-"+id, s.at)
			if err == nil && !ok {
				t.Fatalf("attempt %s did not take its receipt", id)
			}
			return err
		})
	}
	running := func(t *testing.T, s *session, id, req, factIssue string, epoch int64) {
		t.Helper()
		want(t, s, id, req, factIssue, epoch)
		start(t, s, id)
		run(t, s, id)
	}
	register := func(t *testing.T, s *session) {
		t.Helper()
		transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
			registered, ok, err := record.DeclareEngineWait(ctx, tx, "legion-test-test-215-architect", s.wait)
			if err != nil || !ok || registered.State != "open" {
				t.Fatalf("register the merger wait: %+v, accepted %t, error %v", registered, ok, err)
			}
			return record.MarkEngineWaitFact(ctx, tx, s.key, s.at)
		})
	}
	ready := func(t *testing.T, s *session, want bool) {
		t.Helper()
		transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
			got, err := record.ReadyEngineWaits(ctx, tx, s.at)
			if err != nil {
				return err
			}
			if want != (len(got) == 1 && got[0] == s.key) || len(got) > 1 {
				t.Fatalf("wait for %s: ready %v, want ready %t", s.state, got, want)
			}
			return nil
		})
		if !want {
			return
		}
		transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
			woken, err := record.ResolveEngineWait(ctx, tx, owner, s.key.WaitID, s.at)
			if err == nil && !woken {
				t.Fatalf("the %s fact did not wake the declared wait", s.state)
			}
			return err
		})
	}
	for _, tc := range []struct {
		name, state string
		before      func(*testing.T, *session)
		after       func(*testing.T, *session)
		ready       bool
	}{
		{name: "running_before_registration", state: "running", ready: true,
			before: func(t *testing.T, s *session) { running(t, s, merger, request, issue, 2) }},
		{name: "running_after_registration", state: "running", ready: true,
			before: func(t *testing.T, s *session) { want(t, s, merger, request, issue, 2); start(t, s, merger) },
			after:  func(t *testing.T, s *session) { run(t, s, merger) }},
		{name: "waiting_after_its_receipt", state: "running", ready: true,
			before: func(t *testing.T, s *session) {
				running(t, s, merger, request, issue, 2)
				transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
					_, ok, err := record.RegisterEngineWait(ctx, tx, record.EngineWait{ID: "merger-own", AttemptID: merger, Issue: issue,
						RunEpoch: 2, ModeEpoch: 1, SessionID: "merger-" + merger, WaitingOn: "confirmation", DeclaredAt: s.at,
						Deadline: s.at.Add(time.Hour), EndsOn: []record.WaitPredicate{{Type: "work.obligation_opened"}}})
					if err == nil && !ok {
						t.Fatal("the merger could not wait")
					}
					return err
				})
			}},
		{name: "running_then_ended", state: "running", ready: false,
			before: func(t *testing.T, s *session) {
				running(t, s, merger, request, issue, 2)
				transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
					_, _, err := record.FinishSessionAttempt(ctx, tx, merger, 1, record.SessionEnded, "voluntary", s.at)
					return err
				})
			}},
		{name: "ended", state: "ended", ready: true,
			after: func(t *testing.T, s *session) {
				running(t, s, merger, request, issue, 2)
				transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
					_, _, err := record.FinishSessionAttempt(ctx, tx, merger, 1, record.SessionEnded, "voluntary", s.at)
					return err
				})
			}},
		{name: "replacement_takes_its_receipt", state: "running", ready: true,
			before: func(t *testing.T, s *session) {
				running(t, s, merger, request, issue, 2)
				transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
					old, _, err := record.ReadSessionAttempt(ctx, tx, merger)
					if err != nil {
						return err
					}
					return record.ReplaceSessionAttempt(ctx, tx, old, successor, 11, s.at)
				})
				start(t, s, successor)
			},
			after: func(t *testing.T, s *session) { run(t, s, successor) }},
		{name: "other_request", state: "running", ready: false,
			before: func(t *testing.T, s *session) { running(t, s, merger, other, issue, 2) }},
		{name: "old_run", state: "running", ready: false,
			before: func(t *testing.T, s *session) { running(t, s, merger, request, issue, 1) }},
		{name: "other_issue", state: "running", ready: false,
			before: func(t *testing.T, s *session) { running(t, s, merger, request, "TEST-216", 2) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := newEngineRequestFixture(t)
			at := w.clockNow()
			s := &session{w: w, ctx: pg.Worker(t.Context(), pg.ClassFacts), at: at, state: tc.state,
				wait: record.EngineWait{ID: "merger-" + tc.state, Issue: issue, SessionID: "architect-session",
					WaitingOn: "the merger to take its work", DeclaredAt: at, Deadline: at.Add(time.Hour),
					EndsOn: []record.WaitPredicate{{Type: "session.fact_recorded", RequestID: request, State: tc.state}}},
				key: record.EngineWaitKey{AttemptID: owner, WaitID: "merger-" + tc.state}}
			transact(t, s, func(ctx context.Context, tx pgx.Tx) error {
				if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: owner, Issue: issue, Revision: 10, RunEpoch: 2,
					ModeEpoch: 1, Role: "architect", Claim: "legion-test-test-215-architect", IntentAt: at}); err != nil {
					return err
				}
				if _, _, err := record.StartSessionAttempt(ctx, tx, owner, 1, s.wait.SessionID); err != nil {
					return err
				}
				_, _, err := record.RunSessionAttempt(ctx, tx, owner, 1, s.wait.SessionID, at)
				return err
			})
			if tc.before != nil {
				tc.before(t, s)
			}
			register(t, s)
			if tc.after != nil {
				ready(t, s, false)
				tc.after(t, s)
			}
			ready(t, s, tc.ready)
		})
	}
}
