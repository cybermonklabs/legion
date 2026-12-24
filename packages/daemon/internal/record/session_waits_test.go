package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestEngineWaitRegistersBeforeReadingObligations(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	attempt := SessionAttempt{ID: "00000000-0000-4000-8000-000000000002", Issue: "TEST-215", Revision: 10, RunEpoch: 2,
		ModeEpoch: 1, Role: "architect", Claim: "fixture-architect", IntentAt: at}
	desired := EngineWait{ID: "wait-for-report", AttemptID: attempt.ID, Issue: attempt.Issue, RunEpoch: attempt.RunEpoch,
		ModeEpoch: attempt.ModeEpoch, SessionID: "actual-session", WaitingOn: "worker report", EndsOn: []WaitPredicate{{Type: "work.obligation_opened"}},
		Deadline: at.Add(time.Hour), DeclaredAt: at}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: attempt.Issue, Project: "TEST",
			Status: "in_progress", Revision: attempt.Revision, RunEpoch: attempt.RunEpoch,
			Mode: "a2", ModeEpoch: attempt.ModeEpoch, AppliedEventSeq: 9}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := WantSessionAttempt(ctx, tx, attempt); err != nil {
			t.Fatal(err)
		}
		if _, _, err := StartSessionAttempt(ctx, tx, attempt.ID, 1, desired.SessionID); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := RunSessionAttempt(ctx, tx, attempt.ID, 1, desired.SessionID, at); err != nil || !ok {
			t.Fatalf("prepare running architect: %v, %v", ok, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, accepted, err := RegisterEngineWait(ctx, tx, desired)
		if err != nil || !accepted || got.State != "open" {
			t.Fatalf("registered wait: %+v, accepted %v, error %v", got, accepted, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		want := EngineWaitKey{AttemptID: desired.AttemptID, WaitID: desired.ID}
		if keys, err := PendingEngineWaitFacts(ctx, tx); err != nil || len(keys) != 1 || keys[0] != want {
			t.Fatalf("unpublished waiting facts: %+v, error %v", keys, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, want, at); err != nil {
			t.Fatal(err)
		}
		if keys, err := PendingEngineWaitFacts(ctx, tx); err != nil || len(keys) != 0 {
			t.Fatalf("acknowledged waiting fact still pending: %v, %v", keys, err)
		}
		deadline := at.Add(time.Hour)
		if _, err := PutEngineObligation(ctx, tx, EngineObligation{ID: "00000000-0000-4000-8000-000000000004", IssueKey: attempt.Issue,
			State: "open", OwedSince: &at, Deadline: &deadline, AppliedEventSeq: 11}); err != nil {
			t.Fatal(err)
		}
		woken, err := ResolveEngineWait(ctx, tx, attempt.ID, desired.ID, at)
		if err != nil || !woken {
			t.Fatalf("the obligation committed between registration and read did not wake the attempt: %v, %v", woken, err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, attempt.ID, desired.ID, deadline); err != nil || woken {
			t.Fatalf("the later timer woke a completed wait again: %v, %v", woken, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if started, err := BeginEngineWake(ctx, tx, desired); err != nil || !started {
			t.Fatalf("begin wake: %t, %v", started, err)
		}
		if err := DeliverEngineWake(ctx, tx, desired, at); err != nil {
			t.Fatal(err)
		}
		if err := MarkEngineWakeFact(ctx, tx, EngineWaitKey{AttemptID: desired.AttemptID, WaitID: desired.ID}, at); err != nil {
			t.Fatal(err)
		}
		desired.ID, desired.EndsOn = "deadline-only", nil
		if _, accepted, err := RegisterEngineWait(ctx, tx, desired); err != nil || !accepted {
			t.Fatalf("register deadline-only wait: %v, %v", accepted, err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, attempt.ID, desired.ID, desired.Deadline); err != nil || woken {
			t.Fatalf("unacknowledged waiting fact allowed a wake: %v, %v", woken, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, EngineWaitKey{AttemptID: attempt.ID, WaitID: desired.ID}, at); err != nil {
			t.Fatal(err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, attempt.ID, desired.ID, desired.Deadline.Add(-time.Second)); err != nil || woken {
			t.Fatalf("deadline woke too early: %v, %v", woken, err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, attempt.ID, desired.ID, desired.Deadline); err != nil || !woken {
			t.Fatalf("deadline did not wake the attempt: %v, %v", woken, err)
		}
	})
}

func TestEngineWaitDoesNotTreatAnExistingObligationAsNew(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"new obligation", "old obligation deadline"} {
		t.Run(cause, func(t *testing.T) {
			st, ctx := migratedStore(t), t.Context()
			at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			deadline := at.Add(time.Minute)
			oldOpened := at.Add(-time.Minute)
			const oldID = "00000000-0000-4000-8000-000000000004"
			a := SessionAttempt{ID: "00000000-0000-4000-8000-000000000002", Issue: "TEST-215",
				Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: "architect", Claim: "fixture-architect", IntentAt: at}
			w := EngineWait{ID: "new-work", Issue: a.Issue, SessionID: "architect-session",
				EndsOn: []WaitPredicate{{Type: "work.obligation_opened"}}, DeclaredAt: at, Deadline: at.Add(time.Hour)}
			put := func(tx pgx.Tx, id string, seq int64, opened time.Time) {
				t.Helper()
				if _, err := PutEngineObligation(ctx, tx, EngineObligation{ID: id, IssueKey: a.Issue, State: "open",
					OwedSince: &opened, Deadline: &deadline, AppliedEventSeq: seq}); err != nil {
					t.Fatal(err)
				}
			}
			inTx(t, st, func(tx pgx.Tx) {
				if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: a.Issue, Project: "TEST",
					Status: "in_progress", Revision: a.Revision, RunEpoch: a.RunEpoch,
					Mode: "a2", ModeEpoch: a.ModeEpoch, AppliedEventSeq: 5}); err != nil {
					t.Fatal(err)
				}
				if _, _, err := WantSessionAttempt(ctx, tx, a); err != nil {
					t.Fatal(err)
				}
				if _, _, err := StartSessionAttempt(ctx, tx, a.ID, 1, w.SessionID); err != nil {
					t.Fatal(err)
				}
				if _, ok, err := RunSessionAttempt(ctx, tx, a.ID, 1, w.SessionID, at); err != nil || !ok {
					t.Fatalf("prepare running architect: %v, %v", ok, err)
				}
				put(tx, oldID, 8, oldOpened)
			})
			key := EngineWaitKey{AttemptID: a.ID, WaitID: w.ID}
			inTx(t, st, func(tx pgx.Tx) {
				if _, ok, err := DeclareEngineWait(ctx, tx, a.Claim, w); err != nil || !ok {
					t.Fatalf("declare wait: %v, %v", ok, err)
				}
				if err := MarkEngineWaitFact(ctx, tx, key, at); err != nil {
					t.Fatal(err)
				}
			})
			check := func(tx pgx.Tx, now time.Time, want bool) {
				t.Helper()
				ready, err := ReadyEngineWaits(ctx, tx, now)
				if err != nil || (len(ready) > 0) != want || (want && (len(ready) != 1 || ready[0] != key)) {
					t.Errorf("ready at %s: %v, error %v; want %v", now, ready, err, want)
				}
				if got, err := ResolveEngineWait(ctx, tx, a.ID, w.ID, now); err != nil || got != want {
					t.Fatalf("wake at %s: %v, error %v; want %v", now, got, err, want)
				}
			}
			inTx(t, st, func(tx pgx.Tx) {
				check(tx, at, false)
				next, err := NextEngineWaitDeadline(ctx, tx)
				if err != nil || next == nil || !next.Equal(deadline) {
					t.Fatalf("next deadline: %v, error %v; want the obligation deadline %s", next, err, deadline)
				}
			})
			deadline = deadline.Add(time.Minute)
			inTx(t, st, func(tx pgx.Tx) {
				put(tx, oldID, 9, oldOpened)
				check(tx, deadline.Add(-time.Minute), false)
				next, err := NextEngineWaitDeadline(ctx, tx)
				if err != nil || next == nil || !next.Equal(deadline) {
					t.Fatalf("next deadline after deferral: %v, error %v; want %s", next, err, deadline)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				if cause == "new obligation" {
					put(tx, "00000000-0000-4000-8000-000000000005", 10, oldOpened)
					check(tx, at.Add(time.Second), true)
				} else {
					check(tx, deadline, true)
				}
			})
		})
	}
}

func TestRegisterEngineWaitUsesSignalCutoff(t *testing.T) {
	t.Parallel()
	for _, eventType := range []string{"review.ready_changed", "evidence.standing_changed"} {
		t.Run(eventType, func(t *testing.T) {
			testdb.RequireUnderBazel(t)
			st, ctx := migratedStore(t), t.Context()
			at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			const target = "00000000-0000-4000-8000-000000000004"
			attempt := SessionAttempt{ID: "00000000-0000-4000-8000-000000000002", Issue: "TEST-215",
				Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: "architect", Claim: "fixture-architect", IntentAt: at}
			wait := EngineWait{ID: "wait-for-signal", AttemptID: attempt.ID, Issue: attempt.Issue, RunEpoch: attempt.RunEpoch,
				ModeEpoch: attempt.ModeEpoch, SessionID: "architect-session", WaitingOn: eventType,
				EndsOn: []WaitPredicate{{Type: eventType, ID: target}}, DeclaredAt: at, Deadline: at.Add(time.Hour)}
			key := EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}
			issue := EngineIssue{IssueKey: attempt.Issue, Project: "TEST", Status: "in_progress", Revision: attempt.Revision,
				RunEpoch: attempt.RunEpoch, Mode: "a2", ModeEpoch: attempt.ModeEpoch, AppliedEventSeq: 9}
			signal := issue
			signal.AppliedEventSeq = 10
			inTx(t, st, func(tx pgx.Tx) {
				if inserted, err := PutEngineIssue(ctx, tx, issue); err != nil || !inserted {
					t.Fatalf("prepare issue: inserted %t, error %v", inserted, err)
				}
				if _, _, err := WantSessionAttempt(ctx, tx, attempt); err != nil {
					t.Fatal(err)
				}
				if _, _, err := StartSessionAttempt(ctx, tx, attempt.ID, 1, wait.SessionID); err != nil {
					t.Fatal(err)
				}
				if _, ok, err := RunSessionAttempt(ctx, tx, attempt.ID, 1, wait.SessionID, at); err != nil || !ok {
					t.Fatalf("prepare running architect: %v, %v", ok, err)
				}
				must(t, PutEngineWaitSignal(ctx, tx, signal, eventType, target, ""))
			})
			inTx(t, st, func(tx pgx.Tx) {
				registered, accepted, err := RegisterEngineWait(ctx, tx, wait)
				if err != nil || !accepted || registered.State != "open" {
					t.Fatalf("register wait: %+v, accepted %t, error %v", registered, accepted, err)
				}
				must(t, MarkEngineWaitFact(ctx, tx, key, at))
			})
			check := func(tx pgx.Tx, wantReady bool) {
				t.Helper()
				ready, err := ReadyEngineWaits(ctx, tx, at)
				if err != nil {
					t.Fatal(err)
				}
				if wantReady {
					if len(ready) != 1 || ready[0] != key {
						t.Errorf("signal after registration: ready %v, want [%v]", ready, key)
					}
				} else if len(ready) != 0 {
					t.Errorf("signal before registration made the wait ready: %v", ready)
				}
				if woken, err := ResolveEngineWait(ctx, tx, attempt.ID, wait.ID, at); err != nil || woken != wantReady {
					t.Fatalf("settled wait at signal sequence %d: %t, error %v; want %t", signal.AppliedEventSeq, woken, err, wantReady)
				}
			}
			inTx(t, st, func(tx pgx.Tx) { check(tx, false) })
			signal.AppliedEventSeq = 11
			inTx(t, st, func(tx pgx.Tx) { must(t, PutEngineWaitSignal(ctx, tx, signal, eventType, target, "")) })
			inTx(t, st, func(tx pgx.Tx) { check(tx, true) })
		})
	}
}
