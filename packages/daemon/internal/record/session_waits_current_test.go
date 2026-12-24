package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestReplacingAnEngineAttemptSupersedesOnlyItsOpenWait(t *testing.T) {
	t.Parallel()
	st, ctx := migratedStore(t), t.Context()
	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	const replacedID = "20000000-0000-4000-8000-000000000002"
	const replacementID = "20000000-0000-4000-8000-000000000003"
	a := SessionAttempt{ID: replacedID, Issue: "TEST-215", Revision: 10, RunEpoch: 2, ModeEpoch: 1,
		Role: "architect", Claim: "fixture-architect", IntentAt: at}
	wait := EngineWait{ID: "wait-report", Issue: a.Issue, SessionID: "same-transcript", WaitingOn: "worker report",
		Deadline: at.Add(time.Hour), DeclaredAt: at}
	start := func(tx pgx.Tx, id string, generation uint64) {
		t.Helper()
		if _, ok, err := StartSessionAttempt(ctx, tx, id, generation, wait.SessionID); err != nil || !ok {
			t.Fatalf("starting attempt %s: %t, %v", id, ok, err)
		}
		if _, ok, err := RunSessionAttempt(ctx, tx, id, generation, wait.SessionID, at); err != nil || !ok {
			t.Fatalf("running attempt %s: %t, %v", id, ok, err)
		}
		stored, ok, err := DeclareEngineWait(ctx, tx, "TEST", a.Claim, wait)
		if err != nil || !ok || stored.AttemptID != id {
			t.Fatalf("declared wait for %s: %+v, %t, %v", id, stored, ok, err)
		}
		if err := MarkEngineWaitFact(ctx, tx, "TEST", EngineWaitKey{AttemptID: id, WaitID: wait.ID}, at); err != nil {
			t.Fatal(err)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: a.Issue, Project: "TEST", Status: "in_progress",
			Revision: a.Revision, RunEpoch: a.RunEpoch, Mode: "a2", ModeEpoch: a.ModeEpoch, AppliedEventSeq: 9}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := WantSessionAttempt(ctx, tx, a); err != nil {
			t.Fatal(err)
		}
		start(tx, replacedID, 1)
	})
	inTx(t, st, func(tx pgx.Tx) {
		old, found, err := ReadSessionAttempt(ctx, tx, replacedID)
		if err != nil || !found {
			t.Fatalf("read old attempt before replacement: %t, %v", found, err)
		}
		if err := ReplaceSessionAttempt(ctx, tx, old, replacementID, 11, at); err != nil {
			t.Fatal(err)
		}
		start(tx, replacementID, 2)
	})
	inTx(t, st, func(tx pgx.Tx) {
		var old, current string
		if err := tx.QueryRow(ctx, `select (select state from declared_waits where attempt_id = $1 and wait_id = $3),
			(select state from declared_waits where attempt_id = $2 and wait_id = $3)`, replacedID, replacementID, wait.ID).
			Scan(&old, &current); err != nil || old != "superseded" || current != "open" {
			t.Errorf("same-session wait states after replacement: old=%q new=%q, want superseded/open: %v", old, current, err)
		}
		if woke, err := ResolveEngineWait(ctx, tx, "TEST", replacedID, wait.ID, wait.Deadline); err != nil || woke {
			t.Fatalf("old deadline affected the replacement: %t, %v", woke, err)
		}
		if woke, err := ResolveEngineWait(ctx, tx, "TEST", replacementID, wait.ID, wait.Deadline); err != nil || !woke {
			t.Fatalf("replacement's own deadline did not wake it: %t, %v", woke, err)
		}
	})
}
