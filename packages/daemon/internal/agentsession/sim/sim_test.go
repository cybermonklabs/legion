package sim

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

// update writes the cores' runs of the saved schedules into the Lean comparison's testdata.
var update = flag.Bool("update", false, "write the saved schedules' core runs to "+schedulesDir)

// schedulesDir is where internal/core/agentsession/leancopy's TestStepAgreesWithLean reads saved
// schedules from.
const schedulesDir = "../../core/agentsession/leancopy/testdata/schedules"

// randomSchedules is how many seeded schedules a run takes, from seed 1.
const randomSchedules = 12

// TestSimulation is c-simulation: the model's runs replayed against the harness, and the harness's
// own driver under injected faults, each of its traces checked against the model's properties.
func TestSimulation(t *testing.T) {
	t.Run("quint", func(t *testing.T) {
		db := openDatabase(t, time.Hour)
		replayQuint(t, db, modelreplay.RunOptions{Main: modelMain, Module: "agentsessionCoreReplay", Seed: "0x1234", Traces: 200, Samples: 200, Steps: 60})
	})
	t.Run("extensions", replayExtensions)
	t.Run("saved", func(t *testing.T) {
		db := openDatabase(t, simLease)
		for _, p := range savedPlans {
			t.Run(p.name, func(t *testing.T) {
				out := runPlan(t, db, p)
				if *update {
					writeSchedules(t, p.name, out.runs)
				}
			})
		}
	})
	t.Run("sweep", func(t *testing.T) { sweep(t, openDatabase(t, simLease)) })
	t.Run("random", func(t *testing.T) {
		db := openDatabase(t, simLease)
		for seed := uint64(1); seed <= randomSchedules; seed++ {
			p := randomPlan(seed)
			t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
		}
	})
}

// writeSchedules writes each core run of a saved schedule as sim-<plan>-<n>.sched, in place of the
// files an earlier run wrote for the plan.
func writeSchedules(t *testing.T, name string, runs []*stepRun) {
	t.Helper()
	old, err := filepath.Glob(filepath.Join(schedulesDir, fmt.Sprintf("sim-%s-*.sched", name)))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range old {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, run := range runs {
		if len(run.events) == 0 {
			continue
		}
		n++
		text := fmt.Sprintf("# TestSimulation/saved/%s: what driver %s fed Step after its acquire.\n", name, run.driver) +
			leancopy.FormatSchedule(run.start, run.events)
		path := filepath.Join(schedulesDir, fmt.Sprintf("sim-%s-%d.sched", name, n))
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := leancopy.ParseSchedule(text); err != nil {
			t.Fatalf("%s does not read back: %v", path, err)
		}
	}
}
