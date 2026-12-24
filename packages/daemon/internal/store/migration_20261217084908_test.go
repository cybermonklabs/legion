package store

import (
	"reflect"
	"testing"
)

const noRoundCountVersion = 20261217084908

const noRoundCountRelease = "the release that counts no review rounds"

var roundColumns = []droppedColumn{
	{"phases", "rounds"}, {"phases", "conflict_rounds"}, {"phases", "cap_told"},
	{"plan_tasks", "rounds"}, {"plan_tasks", "conflict_rounds"}, {"plan_tasks", "cap_told"},
}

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

func TestTheRoundCountsWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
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
	if applied := migrateThrough(t, store, noRoundCountVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations; want this one", applied)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeAfter) {
		extra, missing := shapeDiff(got, shapeAfter)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
}
