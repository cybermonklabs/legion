package store

import (
	"context"
	"reflect"
	"testing"
)

// noRoundCountVersion is the version of the migration this file tests, which drops the counts of
// review rounds and deletes the notices the cap and the next-change count wrote.
const noRoundCountVersion = 20261216115619

// noRoundCountRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const noRoundCountRelease = "the release that counts no review rounds"

// roundColumns is each column the migration drops, by its table.
var roundColumns = []droppedColumn{
	{"phases", "rounds"}, {"phases", "conflict_rounds"}, {"phases", "cap_told"},
	{"plan_tasks", "rounds"}, {"plan_tasks", "conflict_rounds"}, {"plan_tasks", "cap_told"},
}

// 20261216115619 takes the counts of review rounds off both tables that held them: a database
// migrated through it holds none of roundColumns. The control is `pass` of each of those tables,
// the count beside them that stays: a migration that dropped the wrong columns, or a test reading
// a table that is not there, fails on the control.
func TestTheRoundCountsLeaveThePhasesAndTheTasks(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, noRoundCountVersion-1)
	for _, column := range roundColumns {
		if columnShape(t, store, column.table, column.column) == "" {
			t.Fatalf("%s.%s is absent before the migration; this test would pass while dropping nothing", column.table, column.column)
		}
	}
	if applied := migrateThrough(t, store, noRoundCountVersion); applied != 1 {
		t.Fatalf("migrate through the round counts applied %d migrations, want this one", applied)
	}
	for _, column := range roundColumns {
		if shape := columnShape(t, store, column.table, column.column); shape != "" {
			t.Errorf("%s.%s after the migration is %q, want no such column", column.table, column.column, shape)
		}
	}
	for _, table := range []string{"phases", "plan_tasks"} {
		if columnShape(t, store, table, "pass") == "" {
			t.Errorf("%s.pass after the migration is gone, want the count beside the rounds kept", table)
		}
	}
}

// The notices no daemon of this release writes go with the columns: every outbox row of kind
// notice or controller_notice whose payload kind is pr-blocked or next-change-count. The control
// is a notice of each kind this release still writes, which the migration keeps, so a delete that
// matched the kind alone, or every notice, fails here.
func TestTheRoundCountsMigrationDeletesTheNoticesNoReleaseWrites(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, noRoundCountVersion-1)
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'LEGION-208', '{"kind": "pr-blocked", "role": "architect", "reason": "the cap"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "next-change-count", "role": "architect", "reason": "the count"}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "next-change-count", "reason": "the count"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "worker-died", "role": "architect", "reason": "the claim failed"}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "tick"}', 0, now(), '')`)
	migrateThrough(t, store, noRoundCountVersion)
	if got, want := rowsAsText(t, store, `select kind || ' ' || (payload->>'kind') from outbox order by id`), []string{
		"notice worker-died", "controller_notice tick",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outbox after the migration holds %q, want the two notices this release still writes: %q", got, want)
	}
}

// The way back of 20261216115619, the last paragraph of its header (migrations.WayBack), leaves
// the schema the release before runs: a store migrated through this migration and then run
// through its way back holds the schema of a store migrated through the migration before it. It
// runs twice with no error, and the roll forward reaches the schema the migration first made.
//
// The faults it catches are a header whose way back is not its last paragraph, which runs the
// header's prose as SQL; a way back with no `if exists`, which aborts its second run; and a way
// back that adds a column back with another type, nullability, default or check, which the shape
// comparison names.
func TestTheRoundCountsWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := emptyStore(t)
	migrateThrough(t, before, noRoundCountVersion-1)
	shapeBefore := schemaShape(t, before)

	store := emptyStore(t)
	migrateThrough(t, store, noRoundCountVersion)
	shapeAfter := schemaShape(t, store)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, noRoundCountVersion, noRoundCountRelease))
		if got := timesRecorded(t, store, noRoundCountVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeBefore) {
		extra, missing := shapeDiff(got, shapeBefore)
		t.Fatalf("the schema after the way back differs from the release before's: extra %q; missing %q", extra, missing)
	}
	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want this one", applied, err)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeAfter) {
		extra, missing := shapeDiff(got, shapeAfter)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
}
