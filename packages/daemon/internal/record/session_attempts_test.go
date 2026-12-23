package record

import (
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
