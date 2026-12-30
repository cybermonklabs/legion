package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
)

const ciReceiptCoverageAlarmDropVersion = 20261224180034

// TestMigrationDropsTheReceiptCoverageAlarmColumn checks that the drop keeps each position row as
// it was, takes ci_event_positions.receipt_coverage_alarmed from the catalog, and leaves the
// table's other columns writable, while a statement that still names the column is refused.
func TestMigrationDropsTheReceiptCoverageAlarmColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, ciReceiptCoverageAlarmDropVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch, receipt_coverage_alarmed)
		values ('dispatch-ci', 0, 41, '2026-12-24 10:00:00+00', '2026-12-24 10:00:01+00', 7, true),
		       ('dispatch-ci', 1, 12, '2026-12-24 09:00:00+00', '2026-12-24 09:00:01+00', 7, false)
	`); err != nil {
		t.Fatalf("seed positions before the migration: %v", err)
	}
	columnExists := func() bool {
		t.Helper()
		var exists bool
		if err := store.Pool.QueryRow(ctx, `
			select exists (select 1 from information_schema.columns
				where table_schema = current_schema() and table_name = 'ci_event_positions' and column_name = 'receipt_coverage_alarmed')
		`).Scan(&exists); err != nil {
			t.Fatalf("read the catalog: %v", err)
		}
		return exists
	}
	if !columnExists() {
		t.Fatal("before the migration: ci_event_positions has no receipt_coverage_alarmed; the control needs the column the migration drops")
	}

	if err := store.migrate(ctx, migrationsThrough(t, ciReceiptCoverageAlarmDropVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", ciReceiptCoverageAlarmDropVersion, err)
	}
	if columnExists() {
		t.Fatal("after the migration: ci_event_positions.receipt_coverage_alarmed is still there; want it dropped")
	}
	var rows string
	if err := store.Pool.QueryRow(ctx, `
		select string_agg(format('%s/%s %s %s', durable, worker, last_applied_seq, stream_epoch), ',' order by durable, worker)
		from ci_event_positions
	`).Scan(&rows); err != nil {
		t.Fatalf("read positions: %v", err)
	}
	if want := "dispatch-ci/0 41 7,dispatch-ci/1 12 7"; rows != want {
		t.Fatalf("after the migration: positions %q, want %q, the rows as written before it", rows, want)
	}
	if _, err := store.Pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 42 where durable = 'dispatch-ci' and worker = 0`); err != nil {
		t.Fatalf("advance a position after the migration: %v", err)
	}
	_, err := store.Pool.Exec(ctx, `update ci_event_positions set receipt_coverage_alarmed = false where durable = 'dispatch-ci' and worker = 0`)
	if !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("a write naming receipt_coverage_alarmed = %v, want undefined_column (%s)", err, pgerrcode.UndefinedColumn)
	}
}
