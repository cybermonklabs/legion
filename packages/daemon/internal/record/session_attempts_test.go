package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSessionAttemptRecordsIntentBeforeReady(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	a := SessionAttempt{ID: "00000000-0000-4000-8000-000000000002", Issue: "TEST-215", Revision: 10, RunEpoch: 2, ModeEpoch: 1,
		Role: "implementer", RequestID: "00000000-0000-4000-8000-000000000001", RuntimeHandle: "rh_fixture", Claim: "fixture-claim", IntentAt: at}
	inTx(t, st, func(tx pgx.Tx) {
		stored, created, err := WantSessionAttempt(ctx, tx, a)
		if err != nil || !created || stored.State != SessionWanted {
			t.Fatalf("persist intent: %+v, created %v, err %v", stored, created, err)
		}
		duplicate := a
		duplicate.ID = "00000000-0000-4000-8000-000000000003"
		stored, created, err = WantSessionAttempt(ctx, tx, duplicate)
		if err != nil || created || stored.ID != a.ID {
			t.Fatalf("repeat request: %+v, created %v, err %v", stored, created, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		started, ok, err := StartSessionAttempt(ctx, tx, a.ID, 1, "actual-session")
		if err != nil || !ok || started.State != SessionStarting || started.SessionID != "actual-session" || started.ReceiptAt != nil {
			t.Fatalf("launch without receipt: %+v, found %v, err %v", started, ok, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		recovered, ok, err := StartSessionAttempt(ctx, tx, a.ID, 2, "actual-session")
		if err != nil || !ok || recovered.ID != a.ID || recovered.RequestID != a.RequestID || recovered.ReceiptAt != nil {
			t.Fatalf("recover the unreceipted attempt: %+v, found %v, err %v", recovered, ok, err)
		}
		if _, ok, err := StartSessionAttempt(ctx, tx, a.ID, 3, "another-session"); err != nil || ok {
			t.Fatalf("recovery changed the reserved identity: found %v, err %v", ok, err)
		}
		if _, accepted, err := RunSessionAttempt(ctx, tx, a.ID, 1, "actual-session", at); err != nil || accepted {
			t.Fatalf("receipt from the previous launch: accepted %v, err %v", accepted, err)
		}
		if _, accepted, err := RunSessionAttempt(ctx, tx, a.ID, 2, "another-session", at); err != nil || accepted {
			t.Fatalf("unrelated session receipt: accepted %v, err %v", accepted, err)
		}
		running, accepted, err := RunSessionAttempt(ctx, tx, a.ID, 2, "actual-session", at)
		if err != nil || !accepted || running.State != SessionRunning || running.AgentKey != "fresh:"+a.ID || running.ReceiptAt == nil {
			t.Fatalf("first ready: %+v, accepted %v, err %v", running, accepted, err)
		}
	})
}

func TestFirstTurnWaitsUntilTheIssueStatusIsKnown(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	at := time.Now()
	issue := EngineIssue{IssueKey: "TEST-215", Project: "TEST", Revision: 10,
		RunEpoch: 2, Mode: "a2", ModeEpoch: 1, AppliedEventSeq: 9}
	attempt := SessionAttempt{ID: "00000000-0000-4000-8000-000000000002", Issue: issue.IssueKey,
		Revision: issue.Revision, RunEpoch: issue.RunEpoch, ModeEpoch: issue.ModeEpoch,
		Role: "implementer", RequestID: "00000000-0000-4000-8000-000000000001", Claim: "fixture-claim", IntentAt: at}
	const session = "registered-session"
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := ApplyEngineIssueIdentity(ctx, tx, issue); err != nil {
			t.Fatal(err)
		}
		if _, added, err := WantSessionAttempt(ctx, tx, attempt); err != nil || !added {
			t.Fatalf("write the request fixture: added %t, error %v", added, err)
		}
		if _, started, err := StartSessionAttempt(ctx, tx, attempt.ID, 1, session); err != nil || !started {
			t.Fatalf("write the launch fixture: started %t, error %v", started, err)
		}
		if _, running, err := RunSessionAttempt(ctx, tx, attempt.ID, 1, session, at); err != nil || !running {
			t.Fatalf("write the receipt fixture: running %t, error %v", running, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if turns, err := ReadyEngineFirstTurns(ctx, tx, issue.Project); err != nil || len(turns) != 0 {
			t.Errorf("a request became eligible for its first turn without a projected status: %+v, %v", turns, err)
		}
		issue.Status, issue.AppliedEventSeq = "testing", 10
		if _, err := ApplyEngineIssueStatus(ctx, tx, issue); err != nil {
			t.Fatal(err)
		}
		want := EngineFirstTurn{AttemptID: attempt.ID, SessionID: session}
		if turns, err := ReadyEngineFirstTurns(ctx, tx, issue.Project); err != nil || len(turns) != 1 || turns[0] != want {
			t.Fatalf("the working status should release the first turn for %+v: %+v, %v", want, turns, err)
		}
	})
}

func TestSessionAttemptEndClosesOnlyItsOpenWait(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"cancel", "replace"} {
		t.Run(ending, func(t *testing.T) {
			st := migratedStore(t)
			ctx := t.Context()
			at := time.Now().Truncate(time.Microsecond)
			old := SessionAttempt{ID: "00000000-0000-4000-8000-000000000031", Issue: "TEST-215",
				Revision: 10, RunEpoch: 2, ModeEpoch: 1, Role: "architect", Claim: "old-claim", IntentAt: at}
			unrelated := old
			unrelated.ID, unrelated.Claim = "00000000-0000-4000-8000-000000000032", "other-claim"
			inTx(t, st, func(tx pgx.Tx) {
				if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: old.Issue, Project: "TEST", Status: "in_progress",
					Revision: old.Revision, RunEpoch: old.RunEpoch, Mode: "a2", ModeEpoch: old.ModeEpoch, AppliedEventSeq: 9}); err != nil {
					t.Fatal(err)
				}
				for _, a := range []SessionAttempt{old, unrelated} {
					if _, added, err := WantSessionAttempt(ctx, tx, a); err != nil || !added {
						t.Fatalf("create attempt: added %t, error %v", added, err)
					}
					if _, started, err := StartSessionAttempt(ctx, tx, a.ID, 2, a.Claim); err != nil || !started {
						t.Fatalf("start attempt: started %t, error %v", started, err)
					}
					if _, running, err := RunSessionAttempt(ctx, tx, a.ID, 2, a.Claim, at); err != nil || !running {
						t.Fatalf("record receipt: running %t, error %v", running, err)
					}
					wait, opened, err := RegisterEngineWait(ctx, tx, "TEST", EngineWait{
						ID: "same-wait-id", AttemptID: a.ID, Issue: a.Issue, SessionID: a.Claim, RunEpoch: a.RunEpoch, ModeEpoch: a.ModeEpoch,
						WaitingOn: "work", DeclaredAt: at, Deadline: at.Add(time.Minute),
					})
					if err != nil || !opened || wait.State != "open" {
						t.Fatalf("open wait: %+v, opened %t, error %v", wait, opened, err)
					}
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				if _, changed, err := FinishSessionAttempt(ctx, tx, old.ID, 1, SessionEnded, "cancelled", at); err != nil || changed {
					t.Fatalf("an old generation ended the attempt: changed %t, error %v", changed, err)
				}
				requireLifecycleWaitState(t, ctx, tx, old.ID, "open")
				if ending == "replace" {
					old.LaunchGeneration = 2
					const replacement = "00000000-0000-4000-8000-000000000033"
					if err := ReplaceSessionAttempt(ctx, tx, old, replacement, 11, at); err != nil {
						t.Fatal(err)
					}
					if a, found, err := ReadSessionAttempt(ctx, tx, replacement); err != nil || !found || a.State != SessionWanted {
						t.Fatalf("replacement attempt: %+v, found %t, error %v", a, found, err)
					}
				} else if _, changed, err := FinishSessionAttempt(ctx, tx, old.ID, 2, SessionEnded, "cancelled", at); err != nil || !changed {
					t.Fatalf("end the exact attempt: changed %t, error %v", changed, err)
				}
				requireLifecycleWaitState(t, ctx, tx, old.ID, "superseded")
				requireLifecycleWaitState(t, ctx, tx, unrelated.ID, "open")
			})
		})
	}
}

func requireLifecycleWaitState(t *testing.T, ctx context.Context, tx pgx.Tx, attemptID, want string) {
	t.Helper()
	var state string
	err := tx.QueryRow(ctx, `select state from declared_waits where attempt_id = $1 and wait_id = 'same-wait-id'`, attemptID).Scan(&state)
	if err != nil || state != want {
		t.Errorf("wait on attempt %s: state %q, error %v; want %s", attemptID, state, err, want)
	}
}
