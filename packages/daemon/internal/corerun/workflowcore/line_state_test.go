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

// loadedStateCases covers current planned and unplanned rows after migration. The ordinary
// task-owned child wait needs a stored task identity, covered by the load-and-settle fixture. A
// stopped task loads as stopped (workflow.TaskStopped), which the core stands in held.
func loadedStateCases() []loadedStateCase {
	steps := []record.PlanStep{{Position: 1}}
	planned := func(state record.TaskState) line {
		return line{task: record.PlanTask{Task: "a", State: state}, planned: true, steps: steps,
			phases: []phase.Phase{phase.Step, phase.Retro, phase.Merging}}
	}
	noMerge := line{task: record.PlanTask{Task: "a", State: record.TaskDone}, planned: true, steps: steps,
		phases: []phase.Phase{phase.Step}}
	unplanned := line{steps: record.TodaysSteps, phases: phase.Order}
	verifying := record.Issue{OwnState: record.IssueVerifying}
	return []loadedStateCase{
		{"waiting", planned(record.TaskWaiting), record.Issue{}, workflow.TaskRunning},
		{"running", planned(record.TaskRunning), record.Issue{}, workflow.TaskRunning},
		{"passed", planned(record.TaskPassed), record.Issue{}, workflow.TaskPassed},
		{"done", planned(record.TaskDone), record.Issue{}, workflow.TaskDone},
		{"done, its issue's close waiting", planned(record.TaskDone), verifying, workflow.TaskVerifying},
		{"done, no merge, its issue verifying", noMerge, verifying, workflow.TaskDone},
		{"stopped", planned(record.TaskStopped), record.Issue{}, workflow.TaskStopped},
		{"left", planned(record.TaskLeft), record.Issue{}, workflow.TaskDone},
		{"no plan rows, running", unplanned, record.Issue{}, workflow.TaskRunning},
		{"no plan rows, verifying", unplanned, verifying, workflow.TaskVerifying},
		{"no plan rows, done", unplanned, record.Issue{OwnState: record.IssueDone}, workflow.TaskDone},
	}
}

var loadedStates = []workflow.TaskState{workflow.TaskRunning, workflow.TaskPassed, workflow.TaskVerifying, workflow.TaskDone,
	workflow.TaskAwaitingChildren, workflow.TaskStopped}

// loadedStateFaults checks the projected state and rejects values outside the current contract.
func loadedStateFaults(state func(line, record.Issue) workflow.TaskState) []string {
	var faults []string
	for _, c := range loadedStateCases() {
		got := state(c.l, c.issue)
		if !slices.Contains(loadedStates, got) {
			faults = append(faults, fmt.Sprintf("%s: loads as %q, not a current core task state", c.name, got))
			continue
		}
		if got != c.want {
			faults = append(faults, fmt.Sprintf("%s: loads as %q, want %q", c.name, got, c.want))
		}
	}
	return faults
}

func TestCurrentRecordTaskStatesLoadWithoutAGenericHold(t *testing.T) {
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
	if got, want := loadedStateFaults(leftNone), []string{`left: loads as "", not a current core task state`}; !slices.Equal(got, want) {
		t.Fatalf("the plant that loads a left task as no state: faults %v, want %v", got, want)
	}
	stoppedRuns := func(l line, issue record.Issue) workflow.TaskState {
		if l.planned && l.task.State == record.TaskStopped {
			return workflow.TaskRunning
		}
		return l.state(issue)
	}
	if got, want := loadedStateFaults(stoppedRuns), []string{`stopped: loads as "running", want "stopped"`}; !slices.Equal(got, want) {
		t.Fatalf("the plant that loads a stopped task as running: faults %v, want %v", got, want)
	}
}
