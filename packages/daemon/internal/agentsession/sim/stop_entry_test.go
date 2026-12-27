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
// fails here, not only in the verifier's leaf list.
func TestSimulationStop(t *testing.T) {
	if os.Getenv("LEGION_TEST_CGROUP_ROOT") == "" {
		t.Fatal("the Stop schedules need LEGION_TEST_CGROUP_ROOT, a delegated cgroup v2 subtree: run them in " +
			"//packages/daemon/internal/agentsession/credentialtest:stop_test, which gives its guest one")
	}
	want := []string{"stop-reaper-no-tool", "stop-replayed-report", "stop-after-lost-generation"}
	part, stride := schedulePart(t, len(stopPlans))
	db := openDatabase(t, simLease)
	var ran []string
	for i := part; i < len(stopPlans); i += stride {
		p := stopPlans[i]
		ran = append(ran, p.name)
		t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
	}
	if stride == 1 && !slices.Equal(ran, want) {
		t.Fatalf("ran the schedules %v, want exactly %v", ran, want)
	}
}
