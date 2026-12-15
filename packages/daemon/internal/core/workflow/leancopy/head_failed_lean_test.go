package leancopy_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// The fixture of the copy's Faults/HeadFailedIgnored.lean (design row 1 of INFRA-3570): issue LEG-7,
// generation 3, owned by LEG-7/architect.

func hfLine(steps ...string) []workflow.LineStep {
	var line []workflow.LineStep
	for _, s := range steps {
		switch s {
		case workflow.Implementer:
			line = append(line, workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer,
				Claim: "LEG-7/implementer", Implements: true, Type: workflow.TypeImplementation})
		case workflow.Tester:
			line = append(line, workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester",
				Attests: true, Type: workflow.TypeTesting})
		case workflow.Merger:
			line = append(line, workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"})
		}
	}
	return line
}

func hfRun(task string, place int64, role string) workflow.Run {
	return workflow.Run{Task: task, Place: place, Role: role, Claim: "LEG-7/" + role, Entry: 1, Given: true}
}

// hfIntegration is the copy's `integration a`, with f's tester owed by effect 1.
func hfIntegration(a workflow.Task) workflow.State {
	return workflow.State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Owner: "LEG-7/architect", Attests: true,
		Tasks: []workflow.Task{a,
			{ID: "f", Line: hfLine(workflow.Tester), At: 1, State: workflow.TaskRunning, Needs: []string{"a"},
				PullState: workflow.PullRequestOpen, PullHead: "f1", JoinedHead: "f1",
				JoinedInputs: []workflow.Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1},
			{ID: "d", Line: hfLine(workflow.Implementer), State: workflow.TaskRunning, Needs: []string{"f"}}},
		Runs: []workflow.Run{hfRun("a", 1, workflow.Implementer), hfRun("f", 1, workflow.Tester)},
		OpenRuns: []workflow.OpenRun{{Generation: 3, Task: "f", Place: 1, Role: workflow.Tester, Claim: "LEG-7/tester",
			Entry: 1}},
		Owed:       []workflow.Owed{{Effect: 1, Claim: "LEG-7/tester", Task: "f", Place: 1, Role: workflow.Tester, Entry: 1}},
		LastEffect: 1}
}

// hfImplementing is the copy's `implementing`, task a at place of its implementer and tester.
func hfImplementing(place int64) workflow.State {
	runs := []workflow.Run{hfRun("a", 1, workflow.Implementer)}
	if place == 2 {
		runs = append(runs, hfRun("a", 2, workflow.Tester))
	}
	return workflow.State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Owner: "LEG-7/architect",
		Tasks: []workflow.Task{{ID: "a", Line: hfLine(workflow.Implementer, workflow.Tester), At: place,
			State: workflow.TaskRunning, PullState: workflow.PullRequestOpen, PullHead: "a1", PassedHead: "a1"}},
		Runs: runs}
}

func hfAt(task, head, kind string) []workflow.Event {
	return []workflow.Event{workflow.NewHeadFailed(200, workflow.HeadFailed{Task: task, Head: head, Kind: kind})}
}

type hfCase struct {
	name   string
	start  workflow.State
	events []workflow.Event
	// moves says the event changes the state: today's core, which ignores the event, disagrees with
	// the copy on it.
	moves bool
}

func headFailedCases() []hfCase {
	onMain := workflow.Task{ID: "a", Line: hfLine(workflow.Implementer, workflow.Merger), At: 2, State: workflow.TaskDone,
		PassedHead: "a1", JoinedHead: "a1"}
	throughF := workflow.Task{ID: "a", Line: hfLine(workflow.Implementer), At: 1, State: workflow.TaskDone,
		PassedHead: "a1", JoinedHead: "a1"}
	var cases []hfCase
	for _, kind := range []string{workflow.HeadFailedCI, workflow.HeadFailedMerge} {
		cases = append(cases,
			hfCase{name: "every input on main cancels, " + kind, start: hfIntegration(onMain), events: hfAt("f", "f1", kind), moves: true},
			hfCase{name: "an input through the task returns, " + kind, start: hfIntegration(throughF), events: hfAt("f", "f1", kind), moves: true})
	}
	return append(cases,
		hfCase{name: "a task that implements returns", start: hfImplementing(2), events: hfAt("a", "a1", workflow.HeadFailedCI), moves: true},
		hfCase{name: "a task at its only implementation step ends its old run", start: hfImplementing(1),
			events: hfAt("a", "a1", workflow.HeadFailedCI), moves: true},
		hfCase{name: "a stale head changes nothing", start: hfIntegration(onMain), events: hfAt("f", "f0", workflow.HeadFailedCI)})
}

// headFailedIgnored is today's core of the copy's Faults/HeadFailedIgnored.lean: head_failed changes
// nothing.
func headFailedIgnored(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	if e.Kind == workflow.EventHeadFailed {
		return s, nil
	}
	return workflow.Step(s, e)
}

func TestHeadFailedAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, c := range headFailedCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, err := compareWithLean(leancopy.Copy, goWorkflow, c.start, c.events, nil)
			if err != nil || d != nil {
				t.Fatalf("Go and the copy disagree: %v %v", d, err)
			}
			// The planted control: a core that ignores the event disagrees with the copy wherever
			// the event moves something, so the comparison sees the event.
			d, err = compareWithLean(leancopy.Copy, goCore{headFailedIgnored, workflow.Recorded}, c.start, c.events, nil)
			if err != nil {
				t.Fatal(err)
			}
			if (d != nil) != c.moves {
				t.Fatalf("a core that ignores head_failed: disagreement %v, want one %v", d, c.moves)
			}
		})
	}
}
