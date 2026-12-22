package store

import (
	"slices"
	"testing"
)

func TestTheBaseMergeWaitWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	const version = 20261222093044
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	if shape := columnShape(t, st, "pull_request_base_merge_waits", "retargeted_base"); shape != "" {
		t.Fatalf("retargeted_base exists before migration: %s", shape)
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("applied %d migrations, want only the base merge wait migration", applied)
	}
	if columnShape(t, st, "pull_request_base_merge_waits", "retargeted_base") == "" {
		t.Fatal("the migration did not create the wait's retarget destination")
	}
	after := schemaShape(t, st)
	undo := wayBackOf(t, version, "the release that keeps base merge waits")
	for pass := 1; pass <= 2; pass++ {
		execAll(t, st, undo)
		if got := timesRecorded(t, st, version); got != 0 {
			t.Fatalf("the version still has %d rows after way back run %d", got, pass)
		}
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Fatalf("the way back changed the release before's schema: extra %q; missing %q", extra, missing)
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want one", applied)
	}
	if got := schemaShape(t, st); !slices.Equal(got, after) {
		extra, missing := shapeDiff(got, after)
		t.Fatalf("the roll forward changed the first migration's schema: extra %q; missing %q", extra, missing)
	}
}
