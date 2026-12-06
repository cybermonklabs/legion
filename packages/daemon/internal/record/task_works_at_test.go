package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The work of a task at a phase goes out only where that task runs an unheld step there
// (Issue.TaskWorksAt), and a delivery or a start that names its plan task is judged by that alone
// (PhaseHolds, HoldsStart): task a held, or stopped, at its merge, its retro, a working step or a
// step of a role the deployment defines, beside task b at the same phase, holds nowhere, though b
// stands the issue in that phase, and b's own work holds. So does b's work at a phase the issue
// does not stand in, a working step after a's, and so does a's acceptance, the architect's step,
// while it runs unheld. A delivery or a start that names no task is judged on the issue's own
// standing (PhaseHoldsNamingNoTask, HoldsStart): the phase the issue stands in, or an unheld retro
// or merge running there. A task named for a phase no step runs as is judged on the issue's phase.
// The zero TaskID names no task, and works and holds nowhere in every row.
//
// The fault it catches is PhaseHolds judging a named task on the issue's standing, as work that
// names no task is judged, under which the rows of a stopped task, of a's retro beside b's while a
// is held at a working step, of b's working step after a's and of a's running acceptance fail.
func TestAHeldOrStoppedTasksWorkHoldsNowhereBesideAnotherTasksStep(t *testing.T) {
	t.Parallel()
	standing := func(at phase.Phase, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: "LEGION-208", Phase: at, Generation: 3}
		issue.Running = RunningOf(issue, true, rows)
		return issue
	}
	heldFrom := func(from phase.Phase, reason HoldReason, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: "LEGION-208", Phase: phase.Held, Hold: &Hold{From: from, Reason: reason}, Generation: 3}
		issue.Running = RunningOf(issue, true, rows)
		return issue
	}
	merge := func(task string, held bool) pods.RunningRow {
		return pods.RunningRow{Task: task, Held: held, Kind: PlaceMerge}
	}
	retro := func(task string, held bool) pods.RunningRow {
		return pods.RunningRow{Task: task, Held: held, Kind: PlaceRetro}
	}
	step := func(task, role string, held bool) pods.RunningRow {
		return pods.RunningRow{Task: task, Held: held, Kind: PlaceStep, Position: 1, Role: role, At: 1}
	}
	type row struct {
		name  string
		issue Issue
		at    phase.Phase
		task  string
		want  bool
	}
	// beside is the three rows of task a, task b and no task at at, where a holds nowhere and both
	// b and a task naming none hold.
	beside := func(name string, issue Issue, at phase.Phase) []row {
		return []row{
			{name + ": a's work", issue, at, "a", false},
			{name + ": b's own work", issue, at, "b", true},
			{name + ": work naming no task, on the issue's standing", issue, at, "", true},
		}
	}
	var rows []row
	rows = append(rows, beside("a held at its merge beside b at its merge",
		standing(phase.Merging, merge("a", true), merge("b", false)), phase.Merging)...)
	rows = append(rows, beside("a stopped at its merge beside b at its merge",
		standing(phase.Merging, merge("b", false)), phase.Merging)...)
	rows = append(rows, beside("a held at its retro beside b at its retro",
		standing(phase.Retro, retro("a", true), retro("b", false)), phase.Retro)...)
	rows = append(rows, beside("a stopped at its retro beside b at its retro",
		standing(phase.Retro, retro("b", false)), phase.Retro)...)
	rows = append(rows, beside("a held at its implementer's step beside b at its implementer's step",
		standing(phase.Implementing, step("a", "implementer", true), step("b", "implementer", false)), phase.Implementing)...)
	rows = append(rows, beside("a stopped at its implementer's step beside b at its implementer's step",
		standing(phase.Implementing, step("b", "implementer", false)), phase.Implementing)...)
	rows = append(rows, beside("a held at a designer's step beside b at an auditor's step",
		standing(phase.Step, step("a", "designer", true), step("b", "auditor", false)), phase.Step)...)
	rows = append(rows, beside("a stopped at a designer's step beside b at an auditor's step",
		standing(phase.Step, step("b", "auditor", false)), phase.Step)...)
	heldAtWork := heldFrom(phase.Implementing, "", step("a", "implementer", true), retro("b", false))
	stoppedAtWork := heldFrom(phase.Implementing, HoldTaskStopped, retro("b", false))
	afterA := standing(phase.Implementing, step("a", "implementer", false), step("b", "tester", false))
	accepting := standing(phase.Implementing, step("a", "acceptance", false), step("b", "implementer", false))
	heldAccepting := standing(phase.Implementing, step("a", "acceptance", true), step("b", "implementer", false))
	rows = append(rows,
		row{"a held at its implementer's step beside b at its retro: a's step", heldAtWork, phase.Implementing, "a", false},
		row{"a held at its implementer's step beside b at its retro: a retro naming a", heldAtWork, phase.Retro, "a", false},
		row{"a held at its implementer's step beside b at its retro: b's own retro", heldAtWork, phase.Retro, "b", true},
		row{"a held at its implementer's step beside b at its retro: a retro naming no task, on the issue's standing", heldAtWork, phase.Retro, "", true},
		row{"a held at its implementer's step beside b at its retro: a step naming no task, on the issue's standing", heldAtWork, phase.Implementing, "", false},
		row{"a stopped at its implementer's step beside b at its retro: a's step", stoppedAtWork, phase.Implementing, "a", false},
		row{"a stopped at its implementer's step beside b at its retro: b's own retro", stoppedAtWork, phase.Retro, "b", true},
		row{"a stopped at its implementer's step beside b at its retro: a retro naming no task, on the issue's standing", stoppedAtWork, phase.Retro, "", true},
		row{"b's tester's step after a's implementer's step: b's own work", afterA, phase.Testing, "b", true},
		row{"b's tester's step after a's implementer's step: work naming no task, on the issue's standing", afterA, phase.Testing, "", false},
		row{"a's acceptance beside b's implementer's step: a's acceptance", accepting, phase.Accepting, "a", true},
		row{"a held at its acceptance beside b's implementer's step: a's acceptance", heldAccepting, phase.Accepting, "a", false},
		row{"a task named for verifying, where the issue stands", standing(phase.Verifying), phase.Verifying, "a", true},
		row{"a task named for held, where the issue stands", heldFrom(phase.Implementing, HoldEscalated, step("a", "implementer", false)), phase.Held, "a", true},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task, named := TaskOf(tc.task)
			if named && standsAtStep(tc.at) {
				if got := tc.issue.TaskWorksAt(task, tc.at); got != tc.want {
					t.Errorf("TaskWorksAt(%q, %s), the issue at %s (hold %+v) with the running steps %+v = %t, want %t",
						tc.task, tc.at, tc.issue.Phase, tc.issue.Hold, tc.issue.Running, got, tc.want)
				}
			}
			if named {
				if got := PhaseHolds(&tc.issue, tc.at, task, tc.issue.Generation); got != tc.want {
					t.Errorf("PhaseHolds of %s for task %q, the issue at %s (hold %+v) with the running steps %+v = %t, want %t",
						tc.at, tc.task, tc.issue.Phase, tc.issue.Hold, tc.issue.Running, got, tc.want)
				}
			} else if got := PhaseHoldsNamingNoTask(&tc.issue, tc.at, tc.issue.Generation); got != tc.want {
				t.Errorf("PhaseHoldsNamingNoTask of %s, the issue at %s (hold %+v) with the running steps %+v = %t, want %t",
					tc.at, tc.issue.Phase, tc.issue.Hold, tc.issue.Running, got, tc.want)
			}
			if tc.issue.TaskWorksAt(TaskID{}, tc.at) || PhaseHolds(&tc.issue, tc.at, TaskID{}, tc.issue.Generation) {
				t.Errorf("the zero TaskID works or holds at %s, the issue at %s with the running steps %+v; want neither",
					tc.at, tc.issue.Phase, tc.issue.Running)
			}
			start := SuperviseRequest{Op: "start", Phase: tc.at, Generation: tc.issue.Generation, PlanTask: tc.task}
			if got := tc.issue.HoldsStart(start); got != tc.want {
				t.Errorf("HoldsStart of a start of %s for task %q = %t, want %t", tc.at, tc.task, got, tc.want)
			}
		})
	}
}
