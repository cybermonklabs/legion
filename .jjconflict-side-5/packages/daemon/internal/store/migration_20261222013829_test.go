package store

import (
	"reflect"
	"testing"
)

const branchStartMarkRemovedVersion = 20261222013829

const branchStartMarkRemovedRelease = "the release that marks no start at the branch"

const branchStartIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-208', 'LEGION-208', 'LEGION', 'Persist every workflow fact', 'implementing', 3, 'in_progress', 'A', 1)`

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
