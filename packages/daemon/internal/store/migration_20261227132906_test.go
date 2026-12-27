package store

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const retainedViewColumnsRelease = "the named columns of the retained views"

func viewShape(t *testing.T, store *Store) []string {
	t.Helper()
	return rowsAsText(t, store, `select 'view ' || c.relname || ' ' || pg_get_viewdef(c.oid, true) from pg_class c
		where c.relkind = 'v' and c.relnamespace = current_schema()::regnamespace order by c.relname`)
}

func fullShape(t *testing.T, store *Store) []string {
	t.Helper()
	shape := append(schemaShape(t, store), viewShape(t, store)...)
	slices.Sort(shape)
	return shape
}

// TestTheRetainedViewsAreTheSameWhicheverOrderTheLaterMigrationsRan builds two stores. The first takes every
// migration in order, and a column on each table under the retained views before the view columns. The second takes
// the view columns right after the task cutover, then every migration between the two, then the same columns. Both
// stores must reach the same schema, view definitions included.
//
// The fault it catches is a view whose columns depend on when it was made, as a view made with t.* does.
func TestTheRetainedViewsAreTheSameWhicheverOrderTheLaterMigrationsRan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const later = `alter table plan_tasks add column view_order_probe text not null default '';
		alter table phases add column view_order_probe text not null default '';
		alter table step_starts add column view_order_probe text not null default ''`
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var between []string
	for _, migration := range all {
		if migration.Version > positionalTaskStorageVersion && migration.Version < migrations.RetainedViewColumns {
			between = append(between, migration.Name)
		}
	}
	if len(between) == 0 {
		t.Fatal("no migration lies between the task cutover and the view columns, so the second order is the first")
	}

	inOrder := emptyStore(t)
	migrateThrough(t, inOrder, migrations.RetainedViewColumns-1)
	execAll(t, inOrder, later)
	applyVersion(t, inOrder, migrations.RetainedViewColumns)
	if _, err := inOrder.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store that took the migrations in order: %v", err)
	}

	reordered := emptyStore(t)
	migrateThrough(t, reordered, positionalTaskStorageVersion)
	applyVersion(t, reordered, migrations.RetainedViewColumns)
	applied, err := reordered.Migrate(ctx)
	if err != nil {
		t.Fatalf("apply the migrations between the task cutover and the view columns after the view columns: %v", err)
	}
	if applied != len(between) {
		t.Fatalf("the second store took %d migrations after the view columns, want the %d between them and the cutover: %v",
			applied, len(between), between)
	}
	execAll(t, reordered, later)
	t.Logf("the second store took these migrations after the view columns: %v", between)

	if got, want := fullShape(t, reordered), fullShape(t, inOrder); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the schema of the second order differs from the first: extra %q; missing %q", extra, missing)
	}
}

// TestTheRetainedViewsDependOnNoColumnAWayBackTakesAway drops, with the views in place, each column that a way back
// or a later migration takes away or adds: plan_tasks.ended_unmerged, verifying_over, does_not_merge and
// legacy_join_evidence, and phases.reviewed_head. Each view reads the stored value while the column stands and the
// column's default after the drop.
//
// The faults it catches are a view that depends on one of these columns, which makes the drop fail (2BP01), and a
// view that does not read the column, or reads no default without it.
func TestTheRetainedViewsDependOnNoColumnAWayBackTakesAway(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-2', 'LEGION-2', 'LEGION', 'root', 'reviewing', 1, 'needs_review', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-2', 1, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, ended_unmerged, verifying_over, does_not_merge)
			values ('LEGION-2', 1, 'a', 1, 'Build it.', 'done', true, true, true)`,
		`insert into phases (issue, role, claim, handoff_commit, verdict, reviewed_head)
			values ('LEGION-2', 'reviewer', 'legion-legion-legion-2-reviewer', '', '', 'abc')`)
	conn, err := pgx.ConnectConfig(ctx, st.Pool().Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open a connection: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	read := func() []string {
		t.Helper()
		rows, err := tx.Query(ctx, `select concat_ws(' ', 'task', task, ended_unmerged, verifying_over, does_not_merge,
				quote_literal(legacy_join_evidence), position) from retained_tasks where issue = 'LEGION-2'
			union all select concat_ws(' ', 'phase', role, quote_literal(reviewed_head), step_place) from retained_phases
				where issue = 'LEGION-2'
			order by 1`)
		if err != nil {
			t.Fatalf("read the retained views: %v", err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the retained views: %v", err)
		}
		return got
	}
	exec(`alter table plan_tasks add column if not exists legacy_join_evidence text not null default ''`)
	exec(`update plan_tasks set legacy_join_evidence = 'archived' where issue = 'LEGION-2'`)
	if got, want := read(), []string{"phase reviewer 'abc' 0", "task a t t t 'archived' 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the views while the columns stand = %q, want the stored values %q", got, want)
	}
	exec(`alter table plan_tasks drop column ended_unmerged, drop column verifying_over, drop column does_not_merge,
		drop column legacy_join_evidence`)
	exec(`alter table phases drop column reviewed_head`)
	if got, want := read(), []string{"phase reviewer '' 0", "task a f f f '' 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the views after the columns were dropped = %q, want each column's default %q", got, want)
	}
}

// TestTheRetainedViewColumnsWayBackGivesBackTheCutoversViewsAndRunsTwice runs the way back twice on a migrated
// store. The views must then be as the task cutover made them on a store that took the migrations in order, and the
// version row must be gone. A roll forward applies the view columns alone and gives back the migrated schema.
//
// The faults it catches are a way back that leaves the named views, gives back views another store would not have,
// keeps the version row, or fails a second time, and a roll forward that does not reach the migrated schema.
func TestTheRetainedViewColumnsWayBackGivesBackTheCutoversViewsAndRunsTwice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	migrated := fullShape(t, st)
	before := emptyStore(t)
	migrateThrough(t, before, migrations.RetainedViewColumns-1)
	want := viewShape(t, before)

	wayBack := wayBackOf(t, migrations.RetainedViewColumns, retainedViewColumnsRelease)
	for run := 1; run <= 2; run++ {
		execAll(t, st, wayBack)
		if got := viewShape(t, st); !reflect.DeepEqual(got, want) {
			extra, missing := shapeDiff(got, want)
			t.Fatalf("the views after way back run %d differ from the task cutover's: extra %q; missing %q", run, extra, missing)
		}
		if got := timesRecorded(t, st, migrations.RetainedViewColumns); got != 0 {
			t.Fatalf("the version rows of the view columns after way back run %d = %d, want none", run, got)
		}
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the view columns alone", applied, err)
	}
	if got := fullShape(t, st); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the schema after the roll forward differs from the migrated one: extra %q; missing %q", extra, missing)
	}
}
