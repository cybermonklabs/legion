package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// taskPullRequestKindsVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const taskPullRequestKindsVersion = 20261204104442

// taskPullRequestKindsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const taskPullRequestKindsRelease = "the release whose merge closes the pull requests of an issue's other tasks"

// taskPullRequestKinds are the two outbox kinds the migration inserts into outbox_kinds, as the
// daemon writes them (record.OutboxKindTaskPullRequestsClose and OutboxKindTaskCopyRemove).
var taskPullRequestKinds = []string{"task_pull_requests_close", "task_copy_remove"}

// addedByTaskPullRequestKinds says whether kind is one of the two kinds this migration inserts
// (taskPullRequestKinds). Both are kinds of a lane (record.LaneKinds), and no database below this
// migration admits either, so the test of a migration below it that reads a release's kinds from
// the lanes leaves them out, as it leaves out the kinds each later migration added before them
// (task_branch, of the task copies' 20261202072600).
func addedByTaskPullRequestKinds(kind record.OutboxKind) bool {
	return slices.Contains(taskPullRequestKinds, string(kind))
}

// taskPullRequestRows is each row of the outbox as text in the order they were queued: its kind,
// its issue and its payload.
const taskPullRequestRows = `select row(id, kind, issue, payload, attempts, next_at, last_error)::text from outbox order by id`

// 20261204104442 admits the outbox kinds task_pull_requests_close and task_copy_remove, by one row
// of outbox_kinds each. The database is one the release before wrote, migrated through every
// version below this one (the newest of them 20261204062900_join_wait), with a pending row of each
// kind its table holds, each on an issue of its own with a payload, an attempt count, a due time and
// an error of its own: the foreign key refuses a row of either new kind before the migration
// (SQLSTATE 23503), which is what shows the fixture is the old shape. Migrated through this one, it
// keeps every row whole, the table holds the kinds it held and the two new ones, the schema is the
// schema it was but for the one version row the migration records (the migration changes a row of a
// table and no column), a row of each new kind is taken and a row of a kind that is none is still
// refused. The way back the migration's header gives, run with a queued row of each new kind
// beside a row of another kind, deletes the two rows of the new kinds alone, takes the two kinds
// out of the table, so the foreign key refuses them again, and deletes the version row, which
// leaves the schema and every other row where they were. The roll forward applies the file again,
// and the way back runs again with no error, where the kinds are already gone and where the table
// is, as the way back of 20261203030347 leaves a store.
//
// The fault it catches is a way back that keeps a kind in the table, which the release before's
// foreign key would then admit with no code to run its row (its control: the way back that keeps
// task_copy_remove in the table, under which the refusal of that kind after the way back fails),
// a migration that inserts one kind alone, which the check of the outbox's every kind
// (TestTheOutboxCheckAdmitsEveryKindWhicheverOrderTheMigrationsRan) and the queue of the other
// kind here refuse, and a migration that changes a column, a constraint, a function or an index
// besides its version row, which the comparison of the schema after the migration refuses.
func TestMigrationTaskPullRequestKindsAdmitsBothKindsAndItsWayBackDeletesTheirRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, taskPullRequestKindsVersion-1)
	known := rowsAsText(t, st, `select kind from outbox_kinds order by kind`)
	for _, kind := range taskPullRequestKinds {
		if slices.Contains(known, kind) {
			t.Fatalf("outbox_kinds below the migration holds %s: the fixture is not the old shape", kind)
		}
	}
	for i, kind := range known {
		if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, jsonb_build_object('pending', $1::text), $3, now() + make_interval(mins => $3), $4)`,
			kind, fmt.Sprintf("LEGION-%d", 300+i), i, fmt.Sprintf("attempt %d failed", i)); err != nil {
			t.Fatalf("queue a pending %s row under the release before: %v", kind, err)
		}
	}
	for _, kind := range taskPullRequestKinds {
		if err := queueRowOfKind(st, kind); !refusedForItsKind(err) {
			t.Fatalf("queueing a %s row below the migration = %v, want the foreign key to refuse it (23503)", kind, err)
		}
	}
	pending := rowsAsText(t, st, taskPullRequestRows)
	shapeBefore := schemaShape(t, st)

	migrateThrough(t, st, taskPullRequestKindsVersion)
	if got := rowsAsText(t, st, taskPullRequestRows); !slices.Equal(got, pending) {
		t.Fatalf("the pending rows after the migration = %v, want the release before's rows whole: %v", got, pending)
	}
	// The table's order by follows the database's collation, which can put gated_steps_publish
	// before gate_seed, and Go's sort the bytes, so the kinds are compared in Go's order.
	held := rowsAsText(t, st, `select kind from outbox_kinds`)
	slices.Sort(held)
	if want := slices.Sorted(slices.Values(slices.Concat(known, taskPullRequestKinds))); !slices.Equal(held, want) {
		t.Fatalf("outbox_kinds after the migration holds %v, want the kinds it held and %v: %v", held, taskPullRequestKinds, want)
	}
	// The migration adds its own row to schema_version (Store.apply) and no column, constraint,
	// function or index: the shape after is the shape before and the one line of that version.
	shapeAfter := append(slices.Clone(shapeBefore), fmt.Sprintf("version %d", taskPullRequestKindsVersion))
	slices.Sort(shapeAfter)
	if got := schemaShape(t, st); !slices.Equal(got, shapeAfter) {
		extra, missing := shapeDiff(got, shapeAfter)
		t.Fatalf("the schema after the migration is not the schema before it and the version row the migration records, which a migration of two rows changes nothing else of:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	for _, kind := range taskPullRequestKinds {
		if err := queueRowOfKind(st, kind); err != nil {
			t.Fatalf("queueing a %s row after the migration: %v, want it taken", kind, err)
		}
	}
	if err := queueRowOfKind(st, "nope"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none after the migration = %v, want the foreign key to refuse it (23503)", err)
	}
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('issue_branch', 'LEGION-208', '{"generation": 1}', 0, now(), '')`)

	wayBack := wayBackOf(t, taskPullRequestKindsVersion, taskPullRequestKindsRelease)
	for run := 1; run <= 2; run++ {
		execAll(t, st, wayBack)
	}
	const queued = `select kind from outbox where kind in ('task_pull_requests_close', 'task_copy_remove', 'issue_branch') and issue = 'LEGION-208' order by id`
	if got, want := rowsAsText(t, st, queued), []string{"issue_branch"}; !slices.Equal(got, want) {
		t.Fatalf("the rows of the three kinds after the way back = %v, want %v: the rows of the two new kinds deleted, which the release before cannot run, and every other row kept", got, want)
	}
	if got, want := rowsAsText(t, st, `select kind from outbox_kinds order by kind`), known; !slices.Equal(got, want) {
		t.Fatalf("outbox_kinds after the way back holds %v, want the kinds the release before holds: %v", got, want)
	}
	for _, kind := range taskPullRequestKinds {
		if err := queueRowOfKind(st, kind); !refusedForItsKind(err) {
			t.Fatalf("queueing a %s row after the way back = %v, want the foreign key to refuse it (23503), as the release before's does", kind, err)
		}
	}
	if got := timesRecorded(t, st, taskPullRequestKindsVersion); got != 0 {
		t.Fatalf("the version rows after the way back = %d, want none", got)
	}
	if got := schemaShape(t, st); !slices.Equal(got, shapeBefore) {
		extra, missing := shapeDiff(got, shapeBefore)
		t.Fatalf("the schema after the way back is not the schema the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}

	migrateThrough(t, st, taskPullRequestKindsVersion)
	if got := timesRecorded(t, st, taskPullRequestKindsVersion); got != 1 {
		t.Fatalf("the version rows after the roll forward = %d, want it recorded again", got)
	}
	for _, kind := range taskPullRequestKinds {
		if err := queueRowOfKind(st, kind); err != nil {
			t.Fatalf("queueing a %s row after the roll forward: %v, want it taken: the file applied again", kind, err)
		}
	}

	// The way back of 20261203030347 drops the table, and a rollback past it runs this way back
	// first, newest first, but each project's session after the first runs each way back again.
	execAll(t, st, `delete from outbox where kind in ('task_pull_requests_close', 'task_copy_remove')`)
	execAll(t, st, wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease))
	if tableExists(t, st, "outbox_kinds") {
		t.Fatal("outbox_kinds stands after the way back of 20261203030347, want it dropped")
	}
	execAll(t, st, wayBack)
}
