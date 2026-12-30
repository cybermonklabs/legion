package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPhaseWorkRevisionAddsItsChecksWithoutReadingTheirTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version, rows = 20261211130303, 10000
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n,
			'implementer', 1, 'ses-' || n, '', 'working', 0, 0, 0, 0
		from generate_series(1, $1::int) as n`, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
		select token, 'delivery-' || token, 'the task', now() from claims`); err != nil {
		t.Fatal(err)
	}
	checks := []struct{ table, name, column string }{
		{"claims", "claims_work_revision_check", "work_revision"},
		{"claims", "claims_completed_phase_revision_check", "completed_phase_revision"},
		{"pending_task_deliveries", "pending_task_deliveries_phase_assignment_revision_check", "phase_assignment_revision"},
	}

	tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	before := phaseWorkScans(t, ctx, tx)
	if _, err := tx.Exec(ctx, migrationNamed(t, "20261211130303_phase_work_revision.up.sql")); err != nil {
		t.Fatalf("run the migration: %v", err)
	}
	after := phaseWorkScans(t, ctx, tx)
	for table, count := range after {
		if scans, read := count.scans-before[table].scans, count.read-before[table].read; scans != 0 || read != 0 {
			t.Errorf("the migration scanned %s %d times, reading %d rows; want no scan", table, scans, read)
		}
	}
	for _, check := range checks {
		before := phaseWorkScans(t, ctx, tx)
		if _, err := tx.Exec(ctx, "alter table "+check.table+" add constraint control_"+check.column+
			" check ("+check.column+" >= 0)"); err != nil {
			t.Fatalf("the control: add %s valid over the rows already there: %v", check.name, err)
		}
		after := phaseWorkScans(t, ctx, tx)
		if scans, read := after[check.table].scans-before[check.table].scans, after[check.table].read-before[check.table].read; scans != 1 || read != rows {
			t.Errorf("the control: adding %s valid scanned %s %d times, reading %d rows; want one scan of all %d, or the count cannot see a check's scan",
				check.name, check.table, scans, read, rows)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	migrateThrough(t, st, version)
	want := []string{
		"claims_completed_phase_revision_check false CHECK ((completed_phase_revision >= 0)) NOT VALID",
		"claims_work_revision_check false CHECK ((work_revision >= 0)) NOT VALID",
		"pending_task_deliveries_phase_assignment_revision_check false CHECK ((phase_assignment_revision >= 0)) NOT VALID",
	}
	if got := rowsAsText(t, st, `select conname || ' ' || convalidated || ' ' || pg_get_constraintdef(oid) from pg_constraint
		where conname like '%revision_check' and conrelid in ('claims'::regclass, 'pending_task_deliveries'::regclass)
		order by conname`); !reflect.DeepEqual(got, want) {
		t.Fatalf("the checks after the migration = %q, want %q", got, want)
	}
	const first = "legion-legion-legion-1-implementer"
	for _, check := range []struct{ name, write string }{
		{"claims_work_revision_check", `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, work_revision)
			values ('legion-legion-legion-0-implementer', 'legion', 'LEGION-0', 'LEGION-0', 'implementer', 1, 'ses-0', '',
				'working', 0, 0, 0, 0, -1)`},
		{"claims_completed_phase_revision_check", `update claims set completed_phase_revision = -1 where token = '` + first + `'`},
		{"pending_task_deliveries_phase_assignment_revision_check",
			`update pending_task_deliveries set phase_assignment_revision = -1 where claim_token = '` + first + `'`},
	} {
		_, err := st.pool.Exec(ctx, check.write)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != check.name {
			t.Errorf("a write below 0 after the migration: %v, want SQLSTATE 23514 on %s", err, check.name)
		}
	}
}

type phaseWorkScanCount struct{ scans, read int64 }

func phaseWorkScans(t *testing.T, ctx context.Context, tx pgx.Tx) map[string]phaseWorkScanCount {
	t.Helper()
	rows, err := tx.Query(ctx, `select relname::text, seq_scan, seq_tup_read from pg_stat_xact_user_tables
		where relname in ('claims', 'pending_task_deliveries')`)
	if err != nil {
		t.Fatalf("read the scans of claims and pending_task_deliveries: %v", err)
	}
	counts := map[string]phaseWorkScanCount{}
	var table string
	var count phaseWorkScanCount
	if _, err := pgx.ForEachRow(rows, []any{&table, &count.scans, &count.read}, func() error {
		counts[table] = count
		return nil
	}); err != nil {
		t.Fatalf("read the scans of claims and pending_task_deliveries: %v", err)
	}
	if len(counts) != 2 {
		t.Fatalf("pg_stat_xact_user_tables shows %v, want claims and pending_task_deliveries", counts)
	}
	return counts
}

func TestTheWayBackOfPhaseWorkRevision(t *testing.T) {
	t.Parallel()
	const version = 20261211130303
	current := emptyStore(t)
	migrateThrough(t, current, version)
	before := emptyStore(t)
	migrateThrough(t, before, version-1)
	conn := openWayBackConn(t, current)
	if _, err := conn.run(t, wayBackOf(t, version, "phase work revision"), ""); err != nil {
		t.Fatalf("run the phase work revision's way back: %v", err)
	}
	if got, want := schemaShape(t, current), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back changed the previous schema: extra %q; missing %q", extra, missing)
	}
}
