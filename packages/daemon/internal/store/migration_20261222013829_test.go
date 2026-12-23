package store

import (
	"reflect"
	"testing"
)

// branchStartMarkRemovedVersion is the version of the migration this file tests, which drops
// issues.branch_started_generation.
const branchStartMarkRemovedVersion = 20261222013829

// branchStartMarkRemovedRelease names the release whose way back the migration's header carries,
// as a failure to read that block names it.
const branchStartMarkRemovedRelease = "the release that marks no start at the branch"

// branchStartIssue is the insert of one issue on a next change, as every release writes the
// columns it names.
const branchStartIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-208', 'LEGION-208', 'LEGION', 'Persist every workflow fact', 'implementing', 3, 'in_progress', 'A', 1)`

// 20261222013829 takes the mark of a next change's start at the branch off the issues: a database
// migrated through it holds no issues.branch_started_generation, and an issue recorded before it
// keeps its row. The control is the column before the migration, with a mark written on it, and
// issues.next_change_start_number beside it, which stays: a migration that dropped the wrong
// column, or a test reading a table that is not there, fails on the control.
func TestTheBranchStartMarkLeavesTheIssues(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, branchStartMarkRemovedVersion-1)
	if columnShape(t, store, "issues", "branch_started_generation") == "" {
		t.Fatal("issues.branch_started_generation is absent before the migration; this test would pass while dropping nothing")
	}
	execAll(t, store, branchStartIssue, `update issues set branch_started_generation = 3 where key = 'LEGION-208'`)
	if got := rowsAsText(t, store, `select branch_started_generation::text from issues where key = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"3"}) {
		t.Fatalf("the mark of LEGION-208 before the migration = %v, want 3", got)
	}
	const kept = `select row(key, tree, phase, generation, status)::text from issues order by key`
	before := rowsAsText(t, store, kept)

	if applied := migrateThrough(t, store, branchStartMarkRemovedVersion); applied != 1 {
		t.Fatalf("migrate through the branch start mark applied %d migrations, want this one", applied)
	}
	if shape := columnShape(t, store, "issues", "branch_started_generation"); shape != "" {
		t.Errorf("issues.branch_started_generation after the migration is %q, want no such column", shape)
	}
	if columnShape(t, store, "issues", "next_change_start_number") == "" {
		t.Error("issues.next_change_start_number after the migration is gone, want the start merge beside the mark kept")
	}
	if after := rowsAsText(t, store, kept); !reflect.DeepEqual(after, before) {
		t.Errorf("the issues after the migration = %v, want each as the release before left it: %v", after, before)
	}
}

// The way back of 20261222013829, the last paragraph of its header (migrations.WayBack), leaves
// the schema the release before runs: a store migrated through this migration and then run
// through its way back holds the schema of a store migrated through the migration before it, and
// an issue recorded while the column was gone reads the column's default, 0, the release before's
// reading of no start at the branch having run. It runs twice with no error, and the roll forward
// reaches the schema the migration first made.
//
// The faults it catches are a header whose way back is not its last paragraph, which runs the
// header's prose as SQL; a way back with no `if not exists`, which aborts its second run; and a
// way back that adds the column back with another type, nullability, default or check, which the
// shape comparison names.
func TestTheBranchStartMarkWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	before := emptyStore(t)
	migrateThrough(t, before, branchStartMarkRemovedVersion-1)
	shapeBefore := schemaShape(t, before)

	store := emptyStore(t)
	migrateThrough(t, store, branchStartMarkRemovedVersion)
	shapeAfter := schemaShape(t, store)
	execAll(t, store, branchStartIssue)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, branchStartMarkRemovedVersion, branchStartMarkRemovedRelease))
		if got := timesRecorded(t, store, branchStartMarkRemovedVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeBefore) {
		extra, missing := shapeDiff(got, shapeBefore)
		t.Fatalf("the schema after the way back differs from the release before's: extra %q; missing %q", extra, missing)
	}
	if got := rowsAsText(t, store, `select branch_started_generation::text from issues where key = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the mark of LEGION-208 after the way back = %v, want 0: no start at the branch ran", got)
	}
	if applied := migrateThrough(t, store, branchStartMarkRemovedVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations; want this one", applied)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeAfter) {
		extra, missing := shapeDiff(got, shapeAfter)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
}
