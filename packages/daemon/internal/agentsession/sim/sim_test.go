package sim

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

// update writes the cores' runs of the saved schedules into the Lean comparison's testdata.
var update = flag.Bool("update", false, "write the saved schedules' core runs to "+schedulesDir)

var (
	schedulePartIndex = flag.Int("sim-part-index", 0, "zero-based simulation partition")
	schedulePartCount = flag.Int("sim-part-count", 1, "number of simulation partitions")
)

func schedulePart(t *testing.T, plans int) (index, count int) {
	t.Helper()
	index, count = *schedulePartIndex, *schedulePartCount
	if count < 1 || count > plans || index < 0 || index >= count {
		t.Fatalf("invalid simulation part index %d of %d for %d cases", index, count, plans)
	}
	return index, count
}

// schedulesDir is where internal/core/agentsession/leancopy's TestStepAgreesWithLean reads saved
// schedules from.
const schedulesDir = "../../core/agentsession/leancopy/testdata/schedules"

// randomSchedules is how many seeded schedules a run takes, from seed 1.
const randomSchedules = 12

// TestSimulation is c-simulation: the model's runs replayed against the harness, and the harness's
// own driver under injected faults, each of its traces checked against the model's properties.
func TestSimulation(t *testing.T) {
	t.Run("quint", testSimulationQuint)
	t.Run("saved", testSimulationSaved)
	t.Run("sweep", testSimulationSweep)
	t.Run("random", testSimulationRandom)
}

func testSimulationQuint(t *testing.T) {
	db := openDatabase(t, time.Hour)
	replayQuint(t, db, modelreplay.RunOptions{Main: modelMain, Module: modelModule, Seed: "0x1234", Traces: 200, Samples: 200, Steps: 60})
}

func testSimulationSaved(t *testing.T) {
	part, stride := schedulePart(t, len(savedPlans))
	db := openDatabase(t, simLease)
	for i := part; i < len(savedPlans); i += stride {
		p := savedPlans[i]
		t.Run(p.name, func(t *testing.T) {
			out := runPlan(t, db, p)
			if *update {
				writeSchedules(t, p.name, out.runs)
			}
		})
	}
}

func testSimulationSweep(t *testing.T) {
	sweep(t, openDatabase(t, simLease))
}

func testSimulationRandom(t *testing.T) {
	part, stride := schedulePart(t, randomSchedules)
	db := openDatabase(t, simLease)
	for i := part; i < randomSchedules; i += stride {
		p := randomPlan(uint64(i + 1))
		t.Run(p.name, func(t *testing.T) { runPlan(t, db, p) })
	}
}

func TestEndsTurnAfterTheLastResult(t *testing.T) {
	t.Parallel()
	for _, first := range []agentsession.CallID{"ending", "ordinary"} {
		t.Run(string(first), func(t *testing.T) {
			s := agentsession.State{Phase: agentsession.Running, Turn: 1, Step: 1, Calling: true}
			feed := func(e agentsession.Event) []agentsession.Effect {
				var effects []agentsession.Effect
				s, effects = agentsession.Step(s, e)
				return effects
			}
			if effects := feed(agentsession.Reply{Seq: 1, Turn: 1, Step: 1, Calls: []agentsession.ToolCall{
				{ID: "ending", Placement: agentsession.PlaceExecutor},
				{ID: "ordinary", Placement: agentsession.PlaceExecutor},
			}}); len(effects) != 2 {
				t.Fatalf("reply planned %v, want two calls", effects)
			}
			feed(agentsession.ToolPlanned{Seq: 2, Call: "ending", EndsTurn: true})
			feed(agentsession.ToolPlanned{Seq: 3, Call: "ordinary"})
			feed(agentsession.ToolStarted{Seq: 4, Call: "ending"})
			feed(agentsession.ToolStarted{Seq: 5, Call: "ordinary"})
			if effects := feed(agentsession.ToolResult{Seq: 6, Call: first}); len(effects) != 0 {
				t.Fatalf("the turn ended before its last result or emitted another effect: %v", effects)
			}
			last := agentsession.CallID("ordinary")
			if first == last {
				last = "ending"
			}
			effects := feed(agentsession.ToolResult{Seq: 7, Call: last})
			for _, e := range effects {
				if _, ok := e.(agentsession.CallModel); ok {
					t.Fatalf("a model call followed the turn's last result: %v", effects)
				}
			}
			if len(effects) != 1 {
				t.Fatalf("last result emitted %v, want exactly one end-turn effect", effects)
			}
			end, ok := effects[0].(agentsession.EndTurn)
			if !ok || end.Code != agentsession.CodeDone || end.EndedBy != "ending" {
				t.Fatalf("last result emitted %v, want EndTurn{done, ending}", effects)
			}
		})
	}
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
