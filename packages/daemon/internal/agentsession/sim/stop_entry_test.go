//go:build simstop

package sim

import (
	"os"
	"testing"
)

// TestSimulationStop runs the Stop schedules (stopPlans). It is compiled only with the simstop tag,
// into //packages/daemon/internal/agentsession/sim:stop_guest, because the schedules complete only
// where the executor has a delegated cgroup root. Without one it refuses to start, rather than
// reporting the executor's shared-cgroup refusal as a schedule failure.
func TestSimulationStop(t *testing.T) {
	if os.Getenv("LEGION_TEST_CGROUP_ROOT") == "" {
		t.Fatal("the Stop schedules need LEGION_TEST_CGROUP_ROOT, a delegated cgroup v2 subtree: run them in " +
			"//packages/daemon/internal/agentsession/credentialtest:stop_test, which gives its guest one")
	}
	part, stride := schedulePart(t, len(stopPlans))
	db := openDatabase(t, simLease)
	for i := part; i < len(stopPlans); i += stride {
		p := stopPlans[i]
		t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
	}
}
