//go:build linux && simstop

package sim

import (
	"os"
	"slices"
	"testing"
)

// stopSchedules is the exact list TestSimulationStop must run, in order. The outer verifier,
// //packages/daemon/internal/agentsession/credentialtest:stop_test, requires the same names as
// leaves directly beneath TestSimulationStop.
var stopSchedules = []string{"stop-reaper-no-tool", "stop-replayed-report", "stop-after-lost-generation",
	"stop-second-generation-no-start"}

// TestSimulationStop runs the Stop schedules (stopPlans). It is compiled only with the simstop tag,
// into //packages/daemon/internal/agentsession/sim:stop_guest, because the schedules complete only
// where the executor has a delegated cgroup root.
//
// It refuses, before it opens anything, every way it could pass on less than every schedule:
// a schedule omitted, duplicated or renamed; a missing cgroup root, database or reaper (the shared
// openDatabase skips without a database, and a skipped guest exits 0); and a sharded run, over
// which a complete list cannot be checked.
func TestSimulationStop(t *testing.T) {
	var names []string
	for _, p := range stopPlans {
		names = append(names, p.name)
	}
	if !slices.Equal(names, stopSchedules) {
		t.Fatalf("the Stop schedules are %v, want exactly %v: one was omitted, duplicated or renamed", names, stopSchedules)
	}
	for _, name := range []string{"LEGION_TEST_CGROUP_ROOT", "LEGION_TEST_PG_DSN", "LEGION_TEST_TOOLREAP"} {
		if os.Getenv(name) == "" {
			t.Fatalf("the Stop schedules need %s: run them in //packages/daemon/internal/agentsession/credentialtest:stop_test, "+
				"which gives its guest a delegated cgroup v2 subtree, a PG18 container and the reaper binary", name)
		}
	}
	// Two ways to shard: Bazel's (rules_go spreads test functions over TEST_TOTAL_SHARDS) and this
	// package's -sim-part-count.
	if n := os.Getenv("TEST_TOTAL_SHARDS"); n != "" && n != "1" {
		t.Fatalf("refusing to run the Stop schedules over TEST_TOTAL_SHARDS=%s: all of them must run in one process", n)
	}
	if _, stride := schedulePart(t, len(stopPlans)); stride != 1 {
		t.Fatalf("refusing to run the Stop schedules over %d parts: all of them must run in one process", stride)
	}
	db := openDatabase(t, simLease)
	for _, p := range stopPlans {
		t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
	}
}
