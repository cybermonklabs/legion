//go:build simstop

package sim

import (
	"os"
	"slices"
	"testing"
)

// TestSimulationStop runs the Stop schedules (stopPlans). It is compiled only with the simstop tag,
// into //packages/daemon/internal/agentsession/sim:stop_guest, because the schedules complete only
// where the executor has a delegated cgroup root. Without one it refuses to start, rather than
// reporting the executor's shared-cgroup refusal as a schedule failure.
//
// The outer verifier, //packages/daemon/internal/agentsession/credentialtest:stop_test, selects this
// test by name and requires each schedule's leaf directly beneath it, with no level between. The
// test also checks it ran exactly the schedules it lists, so a schedule dropped from the build
// fails here, not only in the verifier's leaf list. That count means nothing over a shard, so the
// test refuses to run sharded rather than skip the count.
func TestSimulationStop(t *testing.T) {
	for _, name := range []string{"LEGION_TEST_CGROUP_ROOT", "LEGION_TEST_PG_DSN", "LEGION_TEST_TOOLREAP"} {
		if os.Getenv(name) == "" {
			// openDatabase skips without a DSN; a skipped guest would exit 0, so it fails here.
			t.Fatalf("the Stop schedules need %s: run them in //packages/daemon/internal/agentsession/credentialtest:stop_test, "+
				"which gives its guest a delegated cgroup v2 subtree, a PG18 container and the reaper binary", name)
		}
	}
	// Two ways to shard, and the count check below needs neither: Bazel's (rules_go spreads test
	// functions over TEST_TOTAL_SHARDS) and this package's -sim-part-count.
	if n := os.Getenv("TEST_TOTAL_SHARDS"); n != "" && n != "1" {
		t.Fatalf("refusing to run the Stop schedules over TEST_TOTAL_SHARDS=%s: the check that every schedule ran "+
			"needs them all in one process", n)
	}
	if _, stride := schedulePart(t, len(stopPlans)); stride != 1 {
		t.Fatalf("refusing to run the Stop schedules over %d parts: the check that every schedule ran needs them all "+
			"in one process", stride)
	}
	want := []string{"stop-reaper-no-tool", "stop-replayed-report", "stop-after-lost-generation"}
	db := openDatabase(t, simLease)
	var ran []string
	for _, p := range stopPlans {
		ran = append(ran, p.name)
		t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
	}
	if !slices.Equal(ran, want) {
		t.Fatalf("ran the schedules %v, want exactly %v", ran, want)
	}
}
