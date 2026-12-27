package workflowcore

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// loadedStateCase is one record state of a task, on its issue, and the core state the loader must give it.
type loadedStateCase struct {
	name  string
	l     line
	issue record.Issue
	want  workflow.TaskState
}

// loadedStateCases is each state the store holds for a task (plan_tasks_state_check, store migration
// 20261206214137_task_attestations: waiting, running, held, passed, done, stopped, left), and a run with no plan rows on
// each state of its issue, with the core state line.state gives it. A planned line steps, then reviews, retro and
// merge, so its done task merges.
func loadedStateCases() []loadedStateCase {
	steps := []record.PlanStep{{Position: 1}}
	planned := func(state record.TaskState, reason record.HoldReason) line {
		return line{task: record.PlanTask{Task: "a", State: state, HoldReason: reason}, planned: true, steps: steps,
			phases: []phase.Phase{phase.Step, phase.Retro, phase.Merging}}
	}
	noMerge := line{task: record.PlanTask{Task: "a", State: record.TaskDone}, planned: true, steps: steps,
		phases: []phase.Phase{phase.Step}}
	unplanned := line{steps: record.TodaysSteps, phases: phase.Order}
	verifying := record.Issue{OwnState: record.IssueVerifying}
	return []loadedStateCase{
		{"waiting", planned(record.TaskWaiting, ""), record.Issue{}, workflow.TaskRunning},
		{"running", planned(record.TaskRunning, ""), record.Issue{}, workflow.TaskRunning},
		{"held", planned(record.TaskHeld, ""), record.Issue{}, workflow.TaskHeld},
		{"held escalated", planned(record.TaskHeld, record.HoldEscalated), record.Issue{}, workflow.TaskHeld},
		{"held for children", planned(record.TaskHeld, record.HoldForChildren), record.Issue{}, workflow.TaskHeldForChildren},
		{"passed", planned(record.TaskPassed, ""), record.Issue{}, workflow.TaskPassed},
		{"done", planned(record.TaskDone, ""), record.Issue{}, workflow.TaskDone},
		{"done, its issue's close waiting", planned(record.TaskDone, ""), verifying, workflow.TaskVerifying},
		{"done, no merge, its issue verifying", noMerge, verifying, workflow.TaskDone},
		{"stopped", planned(record.TaskStopped, ""), record.Issue{}, workflow.TaskHeld},
		{"left", planned(record.TaskLeft, ""), record.Issue{}, workflow.TaskDone},
		{"no plan rows, running", unplanned, record.Issue{}, workflow.TaskRunning},
		{"no plan rows, verifying", unplanned, verifying, workflow.TaskVerifying},
		{"no plan rows, done", unplanned, record.Issue{OwnState: record.IssueDone}, workflow.TaskDone},
		{"no plan rows, held", unplanned, record.Issue{Hold: &record.Hold{From: phase.Implementing}}, workflow.TaskHeld},
	}
}

// loadedFour is the core's states outside a hold, the Lean copy's LoadedState (Fact.lean): what the review handler
// reads of a task it reviews.
var loadedFour = []workflow.TaskState{workflow.TaskRunning, workflow.TaskPassed, workflow.TaskVerifying, workflow.TaskDone}

// loadedHolds is the core's holds, which the Lean copy's NoHolds excludes.
var loadedHolds = []workflow.TaskState{workflow.TaskHeld, workflow.TaskHeldForChildren, workflow.TaskAwaitingChildren}

// loadedStateFaults is each case state gives a state other than the one the record holds, or a state that is none of
// the core's four and no hold.
func loadedStateFaults(state func(line, record.Issue) workflow.TaskState) []string {
	var faults []string
	for _, c := range loadedStateCases() {
		got := state(c.l, c.issue)
		if !slices.Contains(loadedFour, got) && !slices.Contains(loadedHolds, got) {
			faults = append(faults, fmt.Sprintf("%s: loads as %q, neither one of the core's four nor a hold", c.name, got))
			continue
		}
		if got != c.want {
			faults = append(faults, fmt.Sprintf("%s: loads as %q, want %q", c.name, got, c.want))
		}
	}
	return faults
}

// TestEveryRecordTaskStateLoadsAsOneOfTheCoresFourOrAHold backs the Lean copy's premise LoadedState of the engine's
// review writes (EngineWrite.reviewHandler and roundSettle, Fact.lean): the loader gives each task the core state its
// record holds (line.state), so a task outside a hold loads as running, passed, verifying or done, and every other
// record state loads as a hold (held, held for its children; a running task whose start the issue's wait on its
// children holds loads as awaiting them, which needs a stored task identity, record.TaskID, so this table holds it
// not), which the copy's NoHolds excludes.
//
// The plants: a loader that loads a passed task as running fails the case "passed"; one that loads a left task as no
// state of the core's fails the case "left". The control: the production loader fails no case.
func TestEveryRecordTaskStateLoadsAsOneOfTheCoresFourOrAHold(t *testing.T) {
	if faults := loadedStateFaults(line.state); len(faults) != 0 {
		t.Fatalf("the loader gives a task a state its record does not hold:\n%v", faults)
	}
	passedRuns := func(l line, issue record.Issue) workflow.TaskState {
		if l.planned && l.task.State == record.TaskPassed {
			return workflow.TaskRunning
		}
		return l.state(issue)
	}
	if got, want := loadedStateFaults(passedRuns), []string{`passed: loads as "running", want "passed"`}; !slices.Equal(got, want) {
		t.Fatalf("the plant that loads a passed task as running: faults %v, want %v", got, want)
	}
	leftNone := func(l line, issue record.Issue) workflow.TaskState {
		if l.planned && l.task.State == record.TaskLeft {
			return ""
		}
		return l.state(issue)
	}
	if got, want := loadedStateFaults(leftNone), []string{`left: loads as "", neither one of the core's four nor a hold`}; !slices.Equal(got, want) {
		t.Fatalf("the plant that loads a left task as no state: faults %v, want %v", got, want)
	}
}
<<<<<<< HEAD

func TestLoadedReviewingStepBelongsToReviewer(t *testing.T) {
	t.Parallel()
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{{Task: "a"}},
		Steps: map[string][]record.PlanStep{
			"a": {
				{Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
				{Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer"},
			},
		},
	}
	loaded, err := linesOf(stored)[0].lineSteps("LEGION", "LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("tester_loads_as_testing", func(t *testing.T) {
		if len(loaded) < 2 || loaded[1].Phase != workflow.Testing || loaded[1].Role != workflow.Tester {
			t.Fatalf("loaded line = %+v; want place 2 to be the tester in testing", loaded)
		}
	})
	t.Run("reviewing_belongs_to_reviewer", func(t *testing.T) {
		found := false
		for i, step := range loaded {
			if step.Phase != workflow.Reviewing {
				continue
			}
			found = true
			if step.Role != workflow.Reviewer {
				t.Errorf("place %d loads in reviewing with role %q, want reviewer", i+1, step.Role)
			}
		}
		if !found {
			t.Fatalf("loaded line has no reviewing entry: %+v", loaded)
		}
	})
}
||||||| merged common ancestors
=======

func TestRetroLineLoadsLastImplementationRole(t *testing.T) {
	t.Parallel()
	l := line{
		task:    record.PlanTask{Task: "a"},
		planned: true,
		steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Task: "a", Position: 2, Role: "coder", Type: "implementation"},
			{Task: "a", Position: 3, Role: "tester", Type: "testing"},
		},
		phases: []phase.Phase{phase.Implementing, phase.Step, phase.Testing, phase.Retro, phase.Merging},
	}
	steps, err := l.lineSteps("legion", "LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	const retro = 4
	if got := steps[retro-1]; got.Phase != workflow.Retro || got.Role != "coder" || got.Claim != "legion-legion-legion-208-coder" {
		t.Fatalf("core retro step = %+v, want the coder role and claim", got)
	}
	for _, tc := range []struct {
		row  record.PhaseRow
		want int64
	}{
		{row: record.PhaseRow{Role: "coder", StepTask: "a"}, want: retro},
		{row: record.PhaseRow{Role: "coder", StepTask: "a", StepPlace: 2}, want: 2},
		{row: record.PhaseRow{Role: "implementer", StepTask: "a"}, want: 0},
	} {
		if got := l.rowPlace(tc.row); got != tc.want {
			t.Errorf("row for %s at plan place %d maps to %d, want %d", tc.row.Role, tc.row.StepPlace, got, tc.want)
		}
	}
}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
