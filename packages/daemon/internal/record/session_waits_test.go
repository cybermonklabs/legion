package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
		got, accepted, err := RegisterEngineWait(ctx, tx, "TEST", desired)
		if err != nil || !accepted || got.State != "open" {
			t.Fatalf("registered wait: %+v, accepted %v, error %v", got, accepted, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		want := EngineWaitKey{AttemptID: desired.AttemptID, WaitID: desired.ID}
		if keys, err := PendingEngineWaitFacts(ctx, tx, "TEST"); err != nil || len(keys) != 1 || keys[0] != want {
			t.Fatalf("unpublished waiting facts: %+v, error %v", keys, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, "TEST", want, at); err != nil {
			t.Fatal(err)
		}
		if keys, err := PendingEngineWaitFacts(ctx, tx, "TEST"); err != nil || len(keys) != 0 {
			t.Fatalf("acknowledged waiting fact still pending: %v, %v", keys, err)
		}
		deadline := at.Add(time.Hour)
		if _, err := PutEngineObligation(ctx, tx, EngineObligation{ID: "00000000-0000-4000-8000-000000000004", IssueKey: attempt.Issue,
			State: "open", OwedSince: &at, Deadline: &deadline, AppliedEventSeq: 11}); err != nil {
			t.Fatal(err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		deadline := at.Add(time.Hour)
		want := EngineWaitKey{AttemptID: desired.AttemptID, WaitID: desired.ID}
		if ready, err := ReadyEngineWaits(ctx, tx, "TEST", at); err != nil || len(ready) != 1 || ready[0] != want {
			t.Fatalf("registration before the read found %v due waits, want only %v: %v", ready, want, err)
		}
		woken, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, desired.ID, at)
		if err != nil || !woken {
			t.Fatalf("the obligation committed between registration and read did not wake the attempt: %v, %v", woken, err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, desired.ID, deadline); err != nil || woken {
			t.Fatalf("the later timer woke a completed wait again: %v, %v", woken, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if started, first, err := BeginEngineWake(ctx, tx, "TEST", desired); err != nil || !started || !first {
			t.Fatalf("begin wake: started %t, first %t, error %v", started, first, err)
		}
		if err := DeliverEngineWake(ctx, tx, "TEST", desired, at); err != nil {
			t.Fatal(err)
		}
		if err := MarkEngineWakeFact(ctx, tx, "TEST", EngineWaitKey{AttemptID: desired.AttemptID, WaitID: desired.ID}, at); err != nil {
			t.Fatal(err)
		}
		desired.ID, desired.EndsOn = "deadline-only", nil
		if _, accepted, err := RegisterEngineWait(ctx, tx, "TEST", desired); err != nil || !accepted {
			t.Fatalf("register deadline-only wait: %v, %v", accepted, err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, desired.ID, desired.Deadline); err != nil || woken {
			t.Fatalf("unacknowledged waiting fact allowed a wake: %v, %v", woken, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, "TEST", EngineWaitKey{AttemptID: attempt.ID, WaitID: desired.ID}, at); err != nil {
			t.Fatal(err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, desired.ID, desired.Deadline.Add(-time.Second)); err != nil || woken {
			t.Fatalf("deadline woke too early: %v, %v", woken, err)
		}
		if woken, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, desired.ID, desired.Deadline); err != nil || !woken {
			t.Fatalf("deadline did not wake the attempt: %v, %v", woken, err)
		}
	})
}

func TestEngineWaitDoesNotTreatAPreviouslyDeferredObligationAsNew(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"new obligation", "old obligation deadline", "already overdue obligation"} {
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
			if cause == "already overdue obligation" {
				w.EndsOn[0].ID = oldID
				deadline = at.Add(-time.Second)
			}
			put := func(tx pgx.Tx, id string, seq int64, opened, due time.Time) {
				t.Helper()
				if _, err := PutEngineObligation(ctx, tx, EngineObligation{ID: id, IssueKey: a.Issue, State: "open",
					OwedSince: &opened, Deadline: &due, AppliedEventSeq: seq}); err != nil {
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
				if cause == "already overdue obligation" {
					put(tx, oldID, 8, oldOpened, deadline)
				} else {
					put(tx, oldID, 8, oldOpened, deadline.Add(-30*time.Second))
					put(tx, oldID, 9, oldOpened, deadline)
				}
			})
			key := EngineWaitKey{AttemptID: a.ID, WaitID: w.ID}
			inTx(t, st, func(tx pgx.Tx) {
				if _, ok, err := DeclareEngineWait(ctx, tx, "TEST", a.Claim, w); err != nil || !ok {
					t.Fatalf("declare wait: %v, %v", ok, err)
				}
				if err := MarkEngineWaitFact(ctx, tx, "TEST", key, at); err != nil {
					t.Fatal(err)
				}
			})
			check := func(tx pgx.Tx, now time.Time, want bool) {
				t.Helper()
				ready, err := ReadyEngineWaits(ctx, tx, "TEST", now)
				if err != nil || (len(ready) > 0) != want || (want && (len(ready) != 1 || ready[0] != key)) {
					t.Errorf("ready at %s: %v, error %v; want %v", now, ready, err, want)
				}
				if got, err := ResolveEngineWait(ctx, tx, "TEST", a.ID, w.ID, now); err != nil || got != want {
					t.Fatalf("wake at %s: %v, error %v; want %v", now, got, err, want)
				}
			}
			if cause == "already overdue obligation" {
				inTx(t, st, func(tx pgx.Tx) {
					next, err := NextEngineWaitDeadline(ctx, tx, "TEST", at)
					if err != nil || next == nil || !next.Equal(deadline) {
						t.Fatalf("next deadline: %v, error %v; want the overdue obligation deadline %s", next, err, deadline)
					}
					check(tx, at, true)
				})
				return
			}
			inTx(t, st, func(tx pgx.Tx) {
				check(tx, at, false)
				next, err := NextEngineWaitDeadline(ctx, tx, "TEST", at)
				if err != nil || next == nil || !next.Equal(deadline) {
					t.Fatalf("next deadline: %v, error %v; want the obligation deadline %s", next, err, deadline)
				}
			})
			deadline = deadline.Add(time.Minute)
			inTx(t, st, func(tx pgx.Tx) {
				put(tx, oldID, 10, oldOpened, deadline)
				check(tx, deadline.Add(-time.Minute), false)
				next, err := NextEngineWaitDeadline(ctx, tx, "TEST", at)
				if err != nil || next == nil || !next.Equal(deadline) {
					t.Fatalf("next deadline after deferral: %v, error %v; want %s", next, err, deadline)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				if cause == "new obligation" {
					put(tx, "00000000-0000-4000-8000-000000000005", 11, oldOpened, deadline)
					check(tx, at.Add(time.Second), true)
				} else {
					check(tx, deadline, true)
				}
			})
		})
	}
}

func TestEngineWaitClosesTheReadDeclarationGap(t *testing.T) {
	t.Parallel()
	st, ctx := migratedStore(t), t.Context()
	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	attempt := SessionAttempt{ID: "10000000-0000-4000-8000-000000000002", Issue: "TEST-215",
		Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: "architect", Claim: "fixture-architect", IntentAt: at}
	const obligation = "1a000000-0000-4000-8000-000000000004"
	const earlierObligation = "1a000000-0000-4000-8000-000000000003"
	wait := EngineWait{ID: "first-report", Issue: attempt.Issue, SessionID: "architect-session", WaitingOn: "worker report",
		EndsOn:   []WaitPredicate{{Type: "work.obligation_opened", ID: obligation}},
		Deadline: at.Add(time.Hour), DeclaredAt: at}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: attempt.Issue, Project: "TEST", Status: "in_progress",
			Revision: attempt.Revision, RunEpoch: attempt.RunEpoch, Mode: "a2", ModeEpoch: attempt.ModeEpoch, AppliedEventSeq: 9}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := WantSessionAttempt(ctx, tx, attempt); err != nil {
			t.Fatal(err)
		}
		if _, _, err := StartSessionAttempt(ctx, tx, attempt.ID, 1, wait.SessionID); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := RunSessionAttempt(ctx, tx, attempt.ID, 1, wait.SessionID, at); err != nil || !ok {
			t.Fatalf("running architect: %t, %v", ok, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		var open int
		if err := tx.QueryRow(ctx, `select count(*) from engine_obligations where issue_key = $1 and state = 'open'`,
			wait.Issue).Scan(&open); err != nil || open != 0 {
			t.Fatalf("architect's read before the report sees %d open obligations, want none: %v", open, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		obligationDue := at.Add(15 * time.Minute)
		if _, err := PutEngineObligation(ctx, tx, EngineObligation{ID: earlierObligation, IssueKey: wait.Issue, State: "open",
			OwedSince: &at, Deadline: &obligationDue, AppliedEventSeq: 9}); err != nil {
			t.Fatal(err)
		}
		if _, err := PutEngineObligation(ctx, tx, EngineObligation{ID: obligation, IssueKey: wait.Issue, State: "open",
			OwedSince: &at, Deadline: &obligationDue, AppliedEventSeq: 10}); err != nil {
			t.Fatal(err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if ready, err := ReadyEngineWaits(ctx, tx, "TEST", at); err != nil || len(ready) != 0 {
			t.Fatalf("reading after the answer committed but before registration found a wait: %v, %v", ready, err)
		}
	})
	key := EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}
	inTx(t, st, func(tx pgx.Tx) {
		stored, accepted, err := DeclareEngineWait(ctx, tx, "TEST", attempt.Claim, wait)
		if err != nil || !accepted || stored.DeclaredEventSeq != 10 {
			t.Fatalf("register after reading the committed answer: %+v, %t, %v", stored, accepted, err)
		}
		wait = stored
		if err := MarkEngineWaitFact(ctx, tx, "TEST", key, at); err != nil {
			t.Fatal(err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		ready, err := ReadyEngineWaits(ctx, tx, "TEST", at)
		if err != nil || len(ready) != 1 || ready[0] != key {
			t.Errorf("the committed obligation was lost across registration: ready %v, error %v", ready, err)
		}
		if woke, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, wait.ID, at); err != nil || !woke {
			t.Fatalf("the committed obligation did not wake the wait before either deadline: %t, %v", woke, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if started, _, err := BeginEngineWake(ctx, tx, "TEST", wait); err != nil || !started {
			t.Fatalf("begin the wake: %t, %v", started, err)
		}
		if err := DeliverEngineWake(ctx, tx, "TEST", wait, at); err != nil {
			t.Fatal(err)
		}
		if err := MarkEngineWakeFact(ctx, tx, "TEST", key, at); err != nil {
			t.Fatal(err)
		}
		wait.ID = "second-report"
		wait.DeclaredAt = at.Add(time.Second)
		if _, accepted, err := DeclareEngineWait(ctx, tx, "TEST", attempt.Claim, wait); err != nil || !accepted {
			t.Fatalf("register a second wait: %t, %v", accepted, err)
		}
		second := EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}
		if err := MarkEngineWaitFact(ctx, tx, "TEST", second, wait.DeclaredAt); err != nil {
			t.Fatal(err)
		}
		if ready, err := ReadyEngineWaits(ctx, tx, "TEST", wait.DeclaredAt); err != nil || len(ready) != 0 {
			t.Errorf("previously delivered obligation woke the second wait early: %v, %v", ready, err)
		}
		if woke, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, wait.ID, wait.DeclaredAt); err != nil || woke {
			t.Fatalf("the same obligation was delivered twice before its deadline: %t, %v", woke, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		wait.ID = "earlier-report"
		wait.EndsOn = []WaitPredicate{{Type: "work.obligation_opened", ID: earlierObligation}}
		if _, accepted, err := DeclareEngineWait(ctx, tx, "TEST", attempt.Claim, wait); err != nil || !accepted {
			t.Fatalf("register a wait for the earlier obligation: %t, %v", accepted, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, "TEST", EngineWaitKey{AttemptID: attempt.ID, WaitID: wait.ID}, wait.DeclaredAt); err != nil {
			t.Fatal(err)
		}
		if woke, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, "second-report", wait.Deadline); err != nil || woke {
			t.Fatalf("the overtaken wait's timer woke its replacement: %t, %v", woke, err)
		}
		if woke, err := ResolveEngineWait(ctx, tx, "TEST", attempt.ID, wait.ID, wait.DeclaredAt); err != nil || !woke {
			t.Fatalf("a wake for a different ID hid the earlier matching obligation: %t, %v", woke, err)
		}
	})
}
