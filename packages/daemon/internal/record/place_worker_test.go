package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// planSteps is the plan rows of task a for steps, a plan's steps, each with the type at its place,
// and each step's agent named as the daemon names it when it stores a plan (NameAgents), since a
// stored step's name is read from that column alone.
func planSteps(t *testing.T, steps string, types ...plan.Type) []PlanStep {
	t.Helper()
	parsed, err := plan.ParseSteps(steps)
	if err != nil {
		t.Fatalf("ParseSteps(%s): %v", steps, err)
	}
	if len(types) != len(parsed) {
		t.Fatalf("%s has %d steps and %d types", steps, len(parsed), len(types))
	}
	rows := make([]PlanStep, len(parsed))
	for i, step := range parsed {
		rows[i] = PlanStep{Task: "a", Position: i + 1, Role: step.Role, AgentKey: step.Key, Type: types[i]}
	}
	return NameAgents(nil, nil, nil, rows)
}

// The owner's report of a step finds it running exactly where the task has plan rows, runs, stands
// at the place the report names, the issue stands, unheld, in the phase of that place, and the
// owner does it; and, on a run with no plan rows, where the report names the default steps'
// acceptance, step 5, while the issue stands, unheld, in accepting. Its refusal,
// OWNER_STEP_NOT_RUNNING, names who works the place where it does not hold.
//
// The row of the owner's retro needs the owner's retro of a task with no step of the type
// implementation (P4's PlaceWorker), and fails before it.
func TestTheOwnersStepRunsOnlyWhereTheOwnerDoesThePlaceTheTaskRunsAt(t *testing.T) {
	t.Parallel()
	owned := planSteps(t, "implementer:owner tester", plan.TypeImplementation, plan.TypeTesting)
	checked := planSteps(t, "checker", plan.TypeTesting)
	for _, tc := range []struct {
		name   string
		phase  phase.Phase
		hold   *Hold
		stored bool
		state  TaskState
		step   int
		place  TaskPlace
		steps  []PlanStep
		runs   bool
	}{
		{"the owner's step that runs", phase.Implementing, nil, true, TaskRunning, 1, ReportedPlace(1), owned, true},
		{"a step of another agent", phase.Testing, nil, true, TaskRunning, 2, ReportedPlace(2), owned, false},
		{"another step than the task's", phase.Testing, nil, true, TaskRunning, 1, ReportedPlace(2), owned, false},
		{"a held issue", phase.Held, &Hold{From: phase.Implementing}, true, TaskRunning, 1, ReportedPlace(1), owned, false},
		{"a stopped task", phase.Implementing, nil, true, TaskStopped, 1, ReportedPlace(1), owned, false},
		{"no plan rows at implementing", phase.Implementing, nil, false, "", 1, TaskPlace{}, nil, false},
		{"no plan rows at the default acceptance", phase.Accepting, nil, false, "", 5, TaskPlace{}, nil, true},
		{"no plan rows, another step than the acceptance", phase.Accepting, nil, false, "", 4, TaskPlace{}, nil, false},
		{"no plan rows, held from the acceptance", phase.Held, &Hold{From: phase.Accepting}, false, "", 5, TaskPlace{}, nil, false},
		{"the owner's retro", phase.Retro, nil, true, TaskRunning, 0, ReportedPlace(0), checked, true},
		{"the merge", phase.Merging, nil, true, TaskRunning, 0, TaskPlace{Kind: PlaceMerge}, checked, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := Issue{Key: "LEGION-1", Tree: "LEGION-1", Phase: tc.phase, Hold: tc.hold}
			if got := OwnerStepRuns(issue, "a", tc.stored, tc.state, tc.step, tc.place, tc.steps); got != tc.runs {
				t.Fatalf("OwnerStepRuns = %t, want %t", got, tc.runs)
			}
			if tc.runs {
				return
			}
			if says := OwnerStepNotRunning(issue, "a", tc.stored, tc.state, tc.step, tc.place, tc.steps); says == "" {
				t.Errorf("OwnerStepNotRunning wrote no refusal for a step that does not run")
			}
		})
	}
}
