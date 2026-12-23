package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The migration adds its three checks NOT VALID, so it reads no row of claims or of
// pending_task_deliveries. A check added valid reads every row of its table under the migration's
// ACCESS EXCLUSIVE lock, and a daemon runs its migrations at boot, before it serves: INFRA's
// claims heap is 3.49 GB. The test counts each table's sequential scans in
// the migration's own transaction (phaseWorkScans), over tables of many rows. The control, in the
// same transaction, adds each check again valid under another name, as the migration's text before
// NOT VALID added it: each counts one scan of its table that reads every row, so a count that
// cannot see a check's scan fails the test, and the rows already there meet each check. Once the
// migration commits, each check stands NOT VALID and refuses a row written below 0.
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
	// A failure below ends the test inside the transaction; the rollback gives the connection back
	// before the store's own cleanup closes the pool. The release absorbs a second rollback.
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

// phaseWorkScanCount is the sequential scans of one table and the rows they read.
type phaseWorkScanCount struct{ scans, read int64 }

// phaseWorkScans is the sequential scans of claims and of pending_task_deliveries that tx's
// session counted so far and has not yet flushed, with the rows they read
// (pg_stat_xact_user_tables). A session flushes its counts only between transactions, so the
// difference of two readings in one transaction is what ran between them.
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

// terminalCapabilityHashVersion is 20261222212959_terminal_capability_hash, which adds the claims
// columns PutClaim writes (terminal_capability_hash, terminal_capability_generation).
const terminalCapabilityHashVersion = 20261222212959

// The older release cannot judge work revisions. The way back removes every certificate and
// pending assignment mark before it removes the revision columns.
func TestTheWayBackOfPhaseWorkRevisionRemovesUnjudgeableEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, 20261211130303)
	applyVersion(t, st, claimPodReplacementHoldVersion)
	applyVersion(t, st, deliveryShimRecordVersion)
	applyVersion(t, st, claimStartObligationVersion)
	applyVersion(t, st, claimWakePlaceVersion)
	applyVersion(t, st, claimAnsweredModelVersion)
	applyVersion(t, st, backgroundSinceVersion)
	applyVersion(t, st, terminalCapabilityHashVersion)
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.WorkRevision = 1
	c.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"assignment"}}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, err := st.Pool().Exec(ctx, `insert into pending_task_deliveries
		(claim_token, delivery_id, task, phase, generation, queued_at, phase_assignment_id, phase_assignment_entry, phase_assignment_revision)
		values ($1, 'phase-task', 'test', 'testing', 1, now(), 'phase-task', 4, 1)`, string(c.Token))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set completed_phase_session=$2,
		completed_phase_generation=1, completed_phase_name='testing', completed_phase_task='task',
		completed_phase_entry=4, completed_phase_revision=1 where token=$1`, string(c.Token), c.Session); err != nil {
		t.Fatal(err)
	}
	conn := openWayBackConn(t, st)
	if _, err := conn.run(t, wayBackOf(t, 20261211130303, "phase work revision"), ""); err != nil {
		t.Fatalf("run the phase work revision's way back: %v", err)
	}
	var session, name, task, assignment string
	var generation, entry, assignmentEntry int64
	err = st.Pool().QueryRow(ctx, `select c.completed_phase_session, c.completed_phase_generation,
		c.completed_phase_name, c.completed_phase_task, c.completed_phase_entry,
		d.phase_assignment_id, d.phase_assignment_entry from claims c
		join pending_task_deliveries d on d.claim_token=c.token where c.token=$1`, string(c.Token)).
		Scan(&session, &generation, &name, &task, &entry, &assignment, &assignmentEntry)
	if err != nil || session != "" || generation != 0 || name != "" || task != "" || entry != 0 || assignment != "" || assignmentEntry != 0 {
		t.Fatalf("the rollback left completion %q/%d/%q/%q/%d and assignment %q/%d: %v",
			session, generation, name, task, entry, assignment, assignmentEntry, err)
	}
}
