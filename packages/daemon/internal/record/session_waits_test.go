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
}
