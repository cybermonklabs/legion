package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestAnOutsideHolderOfThePlanTaskKeepsTheDefaultPlanUnselected reads the decision the daemon takes for an issue
// its own project admitted and that has no plan yet: taskGraphInputs, then taskgraph.Decide, as applyTaskSnapshot
// does. The control is the issue whose plan task the daemon's own team holds: it selects its one default plan.
// When an outside team's run holds that plan task instead, the daemon selects no default plan and launches
// nothing, so no default step runs before the holder selects a plan.
func TestAnOutsideHolderOfThePlanTaskKeepsTheDefaultPlanUnselected(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-301"
		home    = "team-run-home"
		outside = "team-run-outside"
		attempt = "attempt-of-the-plan-task"
	)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	local := taskIssueFacts{admitted: true, generation: 1}
	snapshot := func(holder, project, teamIssue string) dispatch.WorkflowSnapshot {
		return dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3, Open: true, Labeled: true, Status: "in_progress",
			Admission: dispatch.WorkflowAdmission{Eligible: true, BlockedBy: []string{}},
			PlanTask:  &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Role: "architect", Attempt: attempt, TeamRun: holder},
			Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", TaskKey: "@plan", TeamRun: holder,
				TeamProject: project, TeamIssue: teamIssue, Current: true}}}
	}

	facts, _, _ := taskGraphInputs(snapshot(home, "LEGION", issue), local, home, now)
	if got, want := taskgraph.Decide(facts), []taskgraph.Action{{Kind: taskgraph.SelectDefault}}; !slices.Equal(got, want) {
		t.Fatalf("control: with its own team holding the plan task, the daemon decided %+v, want its default plan %+v", got, want)
	}
	facts, _, _ = taskGraphInputs(snapshot(outside, "ACME", "ACME-7"), local, home, now)
	if got := taskgraph.Decide(facts); len(got) != 0 {
		t.Fatalf("while team run %s holds the plan task and no plan is selected, the daemon decided %+v, want no default plan and no launch",
			outside, got)
	}
}
