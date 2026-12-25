package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func keptWorkerStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) (int64, bool) {
	t.Helper()
	var ids []int64
	var marks []bool
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select id, coalesce(payload->>'needsSlot', '') = 'true' from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2
			and payload ? 'task' and payload ? 'phase' order by id`, key, string(role))
		if err != nil {
			t.Fatalf("list the %s's starts of %s: %v", role, key, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var marked bool
			if err := rows.Scan(&id, &marked); err != nil {
				t.Fatalf("scan a start of %s: %v", key, err)
			}
			ids, marks = append(ids, id), append(marks, marked)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the starts of %s: %v", key, err)
		}
	})
	if len(ids) != 1 {
		t.Fatalf("the %s's phase-worker starts of %s = %v, want one", role, key, ids)
	}
	return ids[0], marks[0]
}

func keptDue(t *testing.T, pool *pgxpool.Pool, key string, id int64) bool {
	t.Helper()
	due := false
	if err := store.TransactWith(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().DueRows(ctx, tx, testProject, key, []record.OutboxKind{record.OutboxKindSupervise}, fixedNow)
		if err != nil {
			return err
		}
		for _, row := range rows {
			due = due || row.ID == id
		}
		return nil
	}); err != nil {
		t.Fatalf("list what a lane may run for %s: %v", key, err)
	}
	return due
}

func keptClaim(t *testing.T, pool *pgxpool.Pool, id int64) (record.OutboxRow, bool) {
	t.Helper()
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = record.NewStore().ClaimRow(ctx, tx, id, fixedNow, time.Minute)
		return err
	}); err != nil {
		t.Fatalf("claim outbox row %d: %v", id, err)
	}
	return row, claimed
}

func keptClaimsStartOf(t *testing.T, pool *pgxpool.Pool, id int64, role claim.Role, at phase.Phase) {
	t.Helper()
	row, claimed := keptClaim(t, pool, id)
	if !claimed || row.ID != id {
		t.Fatalf("the lane's claim of row %d = %+v, claimed %t; want it claimed", id, row, claimed)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the claimed row %d: %v", id, err)
	}
	if start, ok := payload.(record.SuperviseRequest); !ok || start.Op != "start" || start.Role != role || start.Phase != at || !start.NeedsSlot {
		t.Fatalf("the claimed row %d = %+v, want the %s's start of %s, marked for the issue's slot", id, payload, role, at)
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().FinishOutbox(ctx, tx, id, row.LeaseToken)
	}); err != nil {
		t.Fatalf("finish outbox row %d under its lease: %v", id, err)
	}
}

func keptAdmittedNow(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, slot := range slots(t, pool) {
		if slot.Issue == key {
			if !slot.AdmittedAt.Equal(fixedNow) {
				t.Fatalf("the slot of %s = %#v, want one granted at %v", key, slot, fixedNow)
			}
			return
		}
	}
	t.Fatalf("slots = %#v, want %s holding one", slots(t, pool), key)
}
