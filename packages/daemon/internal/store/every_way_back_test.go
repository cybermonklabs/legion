package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Each embedded migration's way back (migrations.WayBack) is SQL that PostgreSQL runs: on a store
// that holds every migration, the chain of every way back, newest first as a rollback runs them
// (runTheWaysBack), runs with no error, a block that names <PROJECT> once for the one project. A
// header whose last paragraph holds prose as well as its block gives that prose to PostgreSQL, which
// refuses the whole block before it runs any statement of it.
//
// The control is the newest way back with a line of prose before it, as such a header gives it:
// PostgreSQL refuses it with a syntax error (SQLSTATE 42601), so a block that holds prose fails this
// test where its turn in the chain comes.
func TestEveryWayBackIsSQLThatPostgreSQLRuns(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	chain, err := migrations.WaysBackAbove(0)
	if err != nil {
		t.Fatalf("read the ways back: %v", err)
	}
	if len(chain) == 0 {
		t.Fatal("no embedded migration carries a way back, so the chain would pass while running nothing")
	}
	conn := openWayBackConn(t, st)
	const prose = "Way back, with every daemon sharing this database stopped:\n"
	_, err = conn.run(t, prose+chain[0].Block, "")
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "42601" {
		t.Fatalf("the way back of %s with a line of prose before it = %v, want a syntax error (42601): the run cannot see a block that holds prose",
			chain[0].Name, err)
	}
	runTheWaysBack(t, conn, 0, 0, "ACME")
}

const fixedTaskBranchesVersion = 20261221082259
const fixedTaskBranchesRelease = "the release that gives tasks fixed branch names"

// The forward migration keeps the numbered branch but adds the reuse records; the
// same branch must survive rollback while the new records and unsent notice disappear.
func TestFixedTaskBranchMigrationPreservesNumberedBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, fixedTaskBranchesVersion-1)
	if _, err := st.Pool().Exec(ctx, `
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('ACME-1', 1, 1, 'owner', 'plan', 'owner', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch)
			values ('ACME-1', 1, 'a', 1, 'Legacy a.', 'waiting', 'legion/ACME-1.a.2');
		insert into plan_branches (issue, generation, branch, one_task) values
			('ACME-1', 1, 'legion/ACME-1', true),
			('ACME-1', 1, 'legion/ACME-1.a.2', false)`); err != nil {
		t.Fatal(err)
	}
	assertBranch := func() {
		t.Helper()
		var branch string
		if err := st.Pool().QueryRow(ctx, `select branch from plan_tasks where issue = 'ACME-1' and task = 'a'`).Scan(&branch); err != nil || branch != "legion/ACME-1.a.2" {
			t.Fatalf("the branch held by a = (%q, %v), want its stored numbered branch", branch, err)
		}
	}
	up := func() {
		t.Helper()
		if got := migrateThrough(t, st, fixedTaskBranchesVersion); got != 1 {
			t.Fatalf("applied %d migrations, want the fixed task branch migration alone", got)
		}
		var hasColumn bool
		if err := st.Pool().QueryRow(ctx, `select exists (select from information_schema.columns
			where table_schema = current_schema() and table_name = 'plan_branches' and column_name = 'one_task')`).Scan(&hasColumn); err != nil || hasColumn {
			t.Fatalf("plan_branches.one_task exists = (%v, %v), want false", hasColumn, err)
		}
		var checkpoints, merges, removals, refReads bool
		if err := st.Pool().QueryRow(ctx, `select to_regclass('task_ref_starts') is not null,
			to_regclass('task_ref_merges') is not null, to_regclass('plan_task_removals') is not null,
			exists (select from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'readded_refs' and not attisdropped)`).
			Scan(&checkpoints, &merges, &removals, &refReads); err != nil || !checkpoints || !merges || !removals || !refReads {
			t.Fatalf("ref starts, merges, removal history and registered heads exist = (%v, %v, %v, %v, %v), want all",
				checkpoints, merges, removals, refReads, err)
		}
		assertBranch()
	}
	up()
	if _, err := st.Pool().Exec(ctx, `insert into plan_branches (issue, generation, branch) values ('ACME-1', 2, 'legion/ACME-1.b')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into task_ref_merges (sha, issue, branch, joins_need)
		values (repeat('a', 40), 'ACME-1', 'legion/ACME-1.b.join', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'ACME-1', '{"kind":"task-ref-kept","role":"architect"}', 0, now(), '');
		insert into processed_events (source, event_id) values
			('task-ref-kept', '1:legion/ACME-1.b'), ('task-ref-kept-open-pull', '1:legion/ACME-1.b'), ('task-ref-retention', '1:legion/ACME-1.b')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, fixedTaskBranchesVersion, fixedTaskBranchesRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("restore allocator schema: %v", err)
	}
	var checkpoints, merges, removals, refReads, notice, mark bool
	if err := st.Pool().QueryRow(ctx, `select to_regclass('task_ref_starts') is not null,
		to_regclass('task_ref_merges') is not null, to_regclass('plan_task_removals') is not null,
		exists (select from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'readded_refs' and not attisdropped),
		exists (select from outbox where payload->>'kind' = 'task-ref-kept'),
		exists (select from processed_events where source in ('task-ref-kept', 'task-ref-kept-open-pull', 'task-ref-retention'))`).
		Scan(&checkpoints, &merges, &removals, &refReads, &notice, &mark); err != nil || checkpoints || merges || removals || refReads || notice || mark {
		t.Fatalf("ref starts, merges, removal history, registered heads, notice and mark after rollback = (%v, %v, %v, %v, %v, %v, %v), want none",
			checkpoints, merges, removals, refReads, notice, mark, err)
	}
	want := []string{"legion/ACME-1=true", "legion/ACME-1.a.2=false", "legion/ACME-1.b=false"}
	got := rowsAsText(t, st, `select branch || '=' || one_task::text from plan_branches order by generation, branch`)
	if !slices.Equal(got, want) {
		t.Fatalf("history after way back = %v, want %v", got, want)
	}
	assertBranch()
	up()
}
