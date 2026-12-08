package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
)

// WriteAuditMark attempts one period mark on a connection from st.WorkPool. It first captures
// clock_timestamp() in a completed read-only autocommit statement, then begins a fresh READ
// COMMITTED transaction. A nonblocking transaction advisory lock elects that transaction; an
// unelected call returns false, nil and inserts nothing. The elected transaction reads the active
// generation through audit_source_generation(), holding its FOR SHARE lock until transaction end,
// then stores its own pg_current_xact_id() with that generation and the earlier clock reading.
// Rotation cannot seal that generation before the marker transaction ends.
//
// True, nil means the mark committed. An error returns false; a lost COMMIT answer may still have
// committed the mark. There is no retry. Cancellation rolls back an open transaction or discards
// its connection if rollback fails. Marks are disposable closure proofs, not audit or facts rows.
func WriteAuditMark(ctx context.Context, st *Store) (bool, error) {
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return false, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var markedAt time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp()`).Scan(&markedAt); err != nil {
		return false, fmt.Errorf("store: read the audit mark's clock: %w", err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	elected, err := advisory.TryXact(ctx, tx, advisory.AuditMark())
	if err != nil {
		return false, fmt.Errorf("store: elect the audit mark transaction: %w", err)
	}
	if !elected {
		return false, nil
	}
	var generation uuid.UUID
	if err := tx.QueryRow(ctx, `select audit_source_generation()`).Scan(&generation); err != nil {
		return false, fmt.Errorf("store: lock the audit mark's active generation: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values ($1, pg_current_xact_id(), $2)`, markedAt, generation); err != nil {
		return false, fmt.Errorf("store: insert the audit mark: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		if commitOutcomeUnknown(err) {
			return false, fmt.Errorf("store: the audit mark's COMMIT outcome is unknown; the mark may have committed: %w", err)
		}
		return false, fmt.Errorf("store: the audit mark's COMMIT failed: %w", err)
	}
	return true, nil
}

// PruneAuditMarks deletes disposable marks older than 24 hours at the statement's database time,
// across all generations, but always retains the newest marked_at (all ties included). It uses
// one autocommit statement on st.WorkPool and returns the number actually deleted, not the number
// that qualified in its snapshot. It never changes audit rows, frozen facts or generations. An
// error returns zero; a lost statement answer may still have committed the deletion. No retry is
// made, and a later call still preserves the newest mark.
func PruneAuditMarks(ctx context.Context, st *Store) (int64, error) {
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return 0, err
	}
	tag, err := pool.Exec(ctx, `delete from audit_marks
		where marked_at < statement_timestamp() - interval '24 hours'
		and marked_at < (select max(marked_at) from audit_marks)`)
	if err != nil {
		return 0, fmt.Errorf("store: prune disposable audit marks: %w", err)
	}
	return tag.RowsAffected(), nil
}

// AuditPeriodClosed reads closure in one short autocommit statement on st.WorkPool, to be called
// before the page's transaction begins. In that statement's snapshot, some committed mark of the
// active generation must have marked_at > until and marker_xid <= the snapshot's xmin. The active
// generation is read from audit_generations, not the protected registry, and neither the time nor
// the generation is cached. Copied predecessor marks cannot prove closure after rotation. No
// transaction or generation lock is left open, and an error never reports closure.
func AuditPeriodClosed(ctx context.Context, st *Store, until time.Time) (bool, error) {
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return false, err
	}
	var closed bool
	if err := pool.QueryRow(ctx, `select exists (select from audit_marks
		where source_generation = (select id from audit_generations where state = 'active')
		and marked_at > $1 and marker_xid <= pg_snapshot_xmin(pg_current_snapshot()))`, until).Scan(&closed); err != nil {
		return false, fmt.Errorf("store: read audit period closure: %w", err)
	}
	return closed, nil
}
