package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

const phaseWorkShapesEnv = "LEGION_PHASE_WORK_REVISION_SHAPES"

const phaseWorkInlineChecks = `alter table claims
  add column work_revision bigint not null default 0 check (work_revision >= 0),
  add column work_revision_op text not null default '',
  add column completed_phase_revision bigint not null default 0 check (completed_phase_revision >= 0);
alter table pending_task_deliveries
  add column phase_assignment_revision bigint not null default 0 check (phase_assignment_revision >= 0);`

type phaseWorkShape struct {
	Name   string `json:"name"`
	Pages  int64  `json:"target_pages"`
	Live   int64  `json:"target_live_rows"`
	Source string `json:"source"`
}

type phaseWorkShapeResult struct {
	Shape          phaseWorkShape `json:"shape"`
	HeapBytes      int64          `json:"heap_bytes"`
	HeapPages      int64          `json:"heap_pages"`
	LiveRows       int64          `json:"live_rows"`
	InlineMillis   []float64      `json:"inline_checks_ms"`
	NotValidMillis []float64      `json:"not_valid_ms"`
	ApplyMillis    float64        `json:"apply_ms"`
	Server         string         `json:"server_version"`
}

//nolint:paralleltest // it times migrations over gigabytes of heap, and a test beside it would share the server's disk and buffers with the runs it times.
func TestPhaseWorkRevisionTimeAtProductionClaimShapes(t *testing.T) {
	if os.Getenv(phaseWorkShapesEnv) != "1" {
		t.Skipf("%s is not 1: this test writes 5.4 GB of claims, which a build Job runs (scripts/e2e/daemon-go-job.sh --env %s=1)",
			phaseWorkShapesEnv, phaseWorkShapesEnv)
	}
	const version = 20261211130303
	shapes := []phaseWorkShape{
		{Name: "INFRA", Pages: 425_589, Live: 18_741, Source: "legion_infra's claims heap, 3.49 GB, read 2026-12-12"},
		{Name: "LINUX", Pages: 233_154, Live: 5_384, Source: "legion_linux_k8s's claims heap, 1.91 GB; live claims as #8938 counted them"},
	}
	var results []phaseWorkShapeResult
	for _, shape := range shapes {
		t.Run(shape.Name, func(t *testing.T) {
			results = append(results, timePhaseWorkRevisionAt(t, version, shape))
		})
	}
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "phase-work-revision-shapes.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func timePhaseWorkRevisionAt(t *testing.T, version int, shape phaseWorkShape) phaseWorkShapeResult {
	t.Helper()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	total := shape.Pages * 3
	for _, statement := range []string{
		`alter table claims alter column session_file set storage plain`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n,
				'implementer', 1, 'ses-' || n, repeat(md5(n::text), 55),
				case when n * $2::bigint / $1::bigint <> (n - 1) * $2::bigint / $1::bigint then 'working' else 'retired' end,
				0, 0, 0, 0
			from generate_series(1::bigint, $1::bigint) as n`,
		`delete from claims where retired`,
		`vacuum claims`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
			select token, 'delivery-' || token, 'the task', now() from claims`,
		`vacuum analyze claims, pending_task_deliveries`,
		`checkpoint`,
	} {
		var args []any
		if strings.Contains(statement, "$1") {
			args = []any{total, shape.Live}
		}
		if _, err := st.pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("build %s's claims: %s: %v", shape.Name, statement, err)
		}
	}
	result := phaseWorkShapeResult{Shape: shape}
	if err := st.pool.QueryRow(ctx, `select pg_relation_size('claims'), pg_relation_size('claims') / 8192,
		(select count(*) from claims), current_setting('server_version')`).
		Scan(&result.HeapBytes, &result.HeapPages, &result.LiveRows, &result.Server); err != nil {
		t.Fatal(err)
	}
	if result.LiveRows != shape.Live || result.HeapPages < shape.Pages*99/100 || result.HeapPages > shape.Pages*101/100 {
		t.Fatalf("%s's claims came out at %d pages and %d live rows, want %d pages (within 1%%) and %d live rows",
			shape.Name, result.HeapPages, result.LiveRows, shape.Pages, shape.Live)
	}
	notValid := migrationNamed(t, "20261211130303_phase_work_revision.up.sql")
	for range 2 {
		for _, arm := range []struct {
			name, sql string
			scans     int64
			into      *[]float64
		}{
			{"the inline checks", phaseWorkInlineChecks, 1, &result.InlineMillis},
			{"the migration's text", notValid, 0, &result.NotValidMillis},
		} {
			*arm.into = append(*arm.into, timePhaseWorkArm(t, ctx, st, arm.name, arm.sql, arm.scans, result.LiveRows))
		}
	}
	var migration migrations.Migration
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version == version {
			migration = m
		}
	}
	start := time.Now()
	if ran, err := st.apply(ctx, migration); err != nil || !ran {
		t.Fatalf("apply %s on %s's claims: ran %v, %v", migration.Name, shape.Name, ran, err)
	}
	result.ApplyMillis = float64(time.Since(start).Microseconds()) / 1000
	t.Logf("%s: claims heap %d bytes (%d pages), %d live claims, PostgreSQL %s: inline checks %v ms, NOT VALID %v ms (rolled back); the daemon's apply %.3f ms",
		shape.Name, result.HeapBytes, result.HeapPages, result.LiveRows, result.Server,
		result.InlineMillis, result.NotValidMillis, result.ApplyMillis)
	if slices.Min(result.InlineMillis) <= slices.Max(result.NotValidMillis) {
		t.Errorf("the control: the inline checks took %v ms and the migration's text %v ms; want every inline run longer",
			result.InlineMillis, result.NotValidMillis)
	}
	if budget := float64((30 * time.Second).Milliseconds()); result.ApplyMillis >= budget {
		t.Errorf("the daemon's apply of the migration took %.3f ms on %s's claims, at or past the boot's %.0f ms", result.ApplyMillis, shape.Name, budget)
	}
	return result
}

func timePhaseWorkArm(t *testing.T, ctx context.Context, st *Store, name, sql string, scans, live int64) float64 {
	t.Helper()
	tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before := phaseWorkScans(t, ctx, tx)
	start := time.Now()
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatalf("run %s: %v", name, err)
	}
	elapsed := float64(time.Since(start).Microseconds()) / 1000
	after := phaseWorkScans(t, ctx, tx)
	for table, count := range after {
		if got, read := count.scans-before[table].scans, count.read-before[table].read; got != scans || read != scans*live {
			t.Errorf("%s scanned %s %d times, reading %d rows; want %d scans of its %d rows", name, table, got, read, scans, live)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return elapsed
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

const terminalCapabilityHashVersion = 20261222212959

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
