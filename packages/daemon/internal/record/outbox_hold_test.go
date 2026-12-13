package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAHeldRowsSessionAndStoredCopySurviveTheLeasedRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background(); st := migratedStore(t); records := NewStore()
	now := time.Now().UTC().Add(-time.Minute)
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issueFixture("LEGION-208")))
		row, err := NewOutboxRow("LEGION-208", RoleMessage{Role:"legion-legion-legion-208-implementer", Body:"Checks passed."}, now); must(t, err)
		id, err = records.EnqueueID(ctx, tx, row); must(t, err)
	})
	step := json.RawMessage(`{"task":"build","kind":"step","position":2,"phase":"implementing"}`)
	var firstHeld time.Time
	for attempt := range 3 {
		inTx(t, st, func(tx pgx.Tx) {
			at := now.Add(time.Duration(attempt)*time.Minute)
			row, ok, err := records.ClaimRow(ctx, tx, id, at, time.Minute); must(t, err); if !ok { t.Fatal("row was not leased") }
			if attempt == 0 {
				must(t, records.HoldOutbox(ctx, tx, id, "stale", "wrong", nil))
				must(t, records.StoreOutboxCopy(ctx, tx, id, "stale", "wrong", 99))
			}
			must(t, records.HoldOutbox(ctx, tx, id, row.LeaseToken, "original-session", step))
			holder, generation := "original-session", uint64(4)
			if attempt == 1 { holder, generation = "original-session", 9 }
			if attempt == 2 { holder, generation = "other-session", 12 }
			must(t, records.StoreOutboxCopy(ctx, tx, id, row.LeaseToken, holder, generation))
			must(t, records.RetryOutbox(ctx, tx, id, row.LeaseToken, at, "waiting", nil))
		})
		inTx(t, st, func(tx pgx.Tx) {
			row, err := scanOutbox(tx.QueryRow(ctx, "select "+outboxColumns+" from outbox where id=$1", id)); must(t, err)
			if row.HeldAt.IsZero() || row.HeldSession != "original-session" { t.Fatalf("held binding %+v", row) }
			if attempt == 0 { firstHeld = row.HeldAt } else if !row.HeldAt.Equal(firstHeld) { t.Fatal("retry moved first hold") }
			var identity map[string]any; must(t, json.Unmarshal(row.HeldStep, &identity)); if identity["task"] != "build" || identity["position"] != float64(2) { t.Fatalf("held step %s", row.HeldStep) }
			wantHolder, wantGeneration := "original-session", uint64(4); if attempt == 2 { wantHolder, wantGeneration = "other-session", 12 }
			if row.StoredFor != wantHolder || row.StoredGeneration != wantGeneration { t.Fatalf("stored for %s generation %d, want %s/%d", row.StoredFor, row.StoredGeneration, wantHolder, wantGeneration) }
		})
	}
}

func TestALegacyHeldRowBindsOnlyWhenANewHoldIsEstablished(t *testing.T) {
	t.Parallel()
	ctx := context.Background(); st := migratedStore(t); records := NewStore(); now := time.Now().UTC().Add(-time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issueFixture("LEGION-208")))
		row, err := NewOutboxRow("LEGION-208", RoleMessage{Role:"legion-legion-legion-208-implementer", Body:"Checks passed."}, now); must(t, err)
		id, err := records.EnqueueID(ctx, tx, row); must(t, err)
		_, err = tx.Exec(ctx, "update outbox set held_at=$2 where id=$1", id, now); must(t, err)
		leased, ok, err := records.ClaimRow(ctx, tx, id, now, time.Minute); must(t, err); if !ok { t.Fatal("no lease") }
		if leased.HeldSession != "" || !leased.HeldAt.Equal(now) { t.Fatalf("legacy binding %+v", leased) }
		must(t, records.HoldOutbox(ctx, tx, id, leased.LeaseToken, "first-session", json.RawMessage(`{"task":"first"}`)))
		must(t, records.HoldOutbox(ctx, tx, id, leased.LeaseToken, "second-session", json.RawMessage(`{"task":"second"}`)))
		stored, err := scanOutbox(tx.QueryRow(ctx, "select "+outboxColumns+" from outbox where id=$1", id)); must(t, err)
		if stored.HeldSession != "first-session" || !stored.HeldAt.Equal(now) { t.Fatalf("hold rebound %+v", stored) }
	})
}
