package daemon

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type earlierCopy struct {
	issue string
	sent  record.Notice
	key   string
	of    int64
	due   time.Time
}

func (c earlierCopy) queue(ctx context.Context, tx pgx.Tx, records record.Store) (id int64, queued bool, err error) {
	original, createdAt, refusals, ok := record.ParseOutboxKey(c.key)
	if !ok {
		return 0, false, fmt.Errorf("the key %q names no outbox row to copy", c.key)
	}
	mark, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('envoy-exception', $1) on conflict do nothing`,
		fmt.Sprintf("legion-outbox:%d#%d", original, c.sent.Resends))
	if err != nil || mark.RowsAffected() == 0 {
		return 0, false, err
	}
	copied := c.sent
	copied.Resends++
	copied.ResendOf = original
	row, err := record.NewOutboxRow(c.issue, copied, c.due)
	if err != nil {
		return 0, false, err
	}
	row.CreatedAt, row.Refusals = createdAt, refusals
	if id, err = records.EnqueueID(ctx, tx, row); err != nil {
		return 0, false, err
	}
	if createdAt.IsZero() {
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('outbox-notice-legacy-copy', $1)`,
			strconv.FormatInt(id, 10)); err != nil {
			return 0, false, err
		}
	}
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, "update "+table+" set claimed_by = $2 where claimed_by = $1", c.of, id); err != nil {
			return 0, false, err
		}
	}
	return id, true, nil
}

func (c earlierCopy) besideItsNotice(t *testing.T, pool *store.Pool, records record.Store) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		copied, queued, err := c.queue(ctx, tx, records)
		if err == nil && !queued {
			return fmt.Errorf("copy %d of %s was queued before", c.sent.Resends+1, c.key)
		}
		id = copied
		return err
	}); err != nil {
		t.Fatalf("leave the copy that an earlier release queued of row %d: %v", c.of, err)
	}
	return id
}

func (c earlierCopy) inPlaceOfItsNotice(t *testing.T, pool *store.Pool, records record.Store) int64 {
	t.Helper()
	id := c.besideItsNotice(t, pool, records)
	if _, err := pool.Exec(t.Context(), "delete from outbox where id = $1", c.of); err != nil {
		t.Fatalf("finish row %d, whose copy is queued: %v", c.of, err)
	}
	return id
}
