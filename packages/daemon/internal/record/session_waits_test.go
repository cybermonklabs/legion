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
		got, accepted, err := RegisterEngineWait(ctx, tx, desired)
		if err != nil || !accepted || got.State != "open" {
			t.Fatalf("registered wait: %+v, accepted %v, error %v", got, accepted, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		want := EngineWaitKey{AttemptID: desired.AttemptID, WaitID: desired.ID}
		if key, found, err := PendingEngineWaitFact(ctx, tx); err != nil || !found || key != want {
			t.Fatalf("unpublished waiting fact: %+v, found %v, error %v", key, found, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, want, at); err != nil {
			t.Fatal(err)
		}
		if _, found, err := PendingEngineWaitFact(ctx, tx); err != nil || found {
			t.Fatalf("acknowledged waiting fact still pending: %v, %v", found, err)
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
		if err := DeliverEngineWake(ctx, tx, desired, at); err != nil {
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
