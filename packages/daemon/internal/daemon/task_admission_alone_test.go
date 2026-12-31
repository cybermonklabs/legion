package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// TestAnAdmissionSlotAloneStartsNoTaskAndNeitherDoesAStop reads the decision the daemon takes
// from a Dispatch workflow snapshot and its own admission and stop facts: taskGraphInputs, then
// taskgraph.Decide, as applyTaskSnapshot does. An admission slot alone, held while the issue is
// still todo, selects no default plan and launches no task, not even a ready one. A stop or a
// parked status starts nothing: it only releases the task the team holds. The admitted issue
// after it leaves todo is the control: the same reading shows its one default plan and its launches.
func TestAnAdmissionSlotAloneStartsNoTaskAndNeitherDoesAStop(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-208"
		team    = "team-run-ours"
		attempt = "attempt-of-the-held-tester"
	)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	snapshot := func(status string, selected bool) dispatch.WorkflowSnapshot {
		s := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3, Open: true, Status: status, Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: true, BlockedBy: []string{}}}
		if selected {
			s.Plan = &dispatch.WorkflowPlan{ID: "plan-1", Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{
				{ID: "planner", Role: "planner"},
				{ID: "tester", Role: "tester"},
			}}
			s.Tasks = []dispatch.WorkflowTaskSlot{
				{ID: "planner", Key: "planner", Role: "planner", ReadinessRevision: 1, Ready: true},
				{ID: "tester", Key: "tester", Role: "tester", ReadinessRevision: 1, Attempt: attempt, TeamRun: team, LaunchReady: true},
			}
		}
		return s
	}
	slotOnly := taskIssueFacts{admitted: true, generation: 1}
	noSlot := taskIssueFacts{generation: 1}
	stopped := taskIssueFacts{admitted: true, generation: 1, stoppedBy: issue}
	launches := []taskgraph.Action{{Kind: taskgraph.Launch, Task: "planner"}, {Kind: taskgraph.Launch, Task: "tester", Attempt: attempt}}
	release := []taskgraph.Action{{Kind: taskgraph.Release, Task: "tester", Attempt: attempt}}

	for _, tc := range []struct {
		name     string
		snapshot dispatch.WorkflowSnapshot
		local    taskIssueFacts
		want     []taskgraph.Action
	}{
		{name: "an admission slot alone while the issue is todo selects no plan",
			snapshot: snapshot("todo", false), local: slotOnly},
		{name: "an admission slot alone while the issue is todo launches no ready task",
			snapshot: snapshot("todo", true), local: slotOnly},
		{name: "an issue in progress without an admission slot starts nothing",
			snapshot: snapshot("in_progress", true), local: noSlot},
		{name: "control: the admitted issue in progress selects its one default plan",
			snapshot: snapshot("in_progress", false), local: slotOnly, want: []taskgraph.Action{{Kind: taskgraph.SelectDefault}}},
		{name: "control: the admitted issue in progress launches its ready tasks",
			snapshot: snapshot("in_progress", true), local: slotOnly, want: launches},
		{name: "a stop before the first task selects no plan",
			snapshot: snapshot("in_progress", false), local: stopped},
		{name: "a stop launches nothing and releases only the held task",
			snapshot: snapshot("in_progress", true), local: stopped, want: release},
		{name: "a parked issue selects no plan",
			snapshot: snapshot("backlog", false), local: slotOnly},
		{name: "a parked issue launches nothing and releases only the held task",
			snapshot: snapshot("backlog", true), local: slotOnly, want: release},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts, _, _ := taskGraphInputs(tc.snapshot, tc.local, team, now)
			if got := taskgraph.Decide(facts); !slices.Equal(got, tc.want) {
				t.Fatalf("status %q with admission slot %t and stop %q decided %+v, want %+v (facts %+v)",
					tc.snapshot.Status, tc.local.admitted, tc.local.stoppedBy, got, tc.want, facts)
			}
		})
	}
}

func TestTheNativeSchedulerUsesDispatchReadinessForEachImplementation(t *testing.T) {
	t.Parallel()
	const team = "team-run-ours"
	snapshot := dispatch.WorkflowSnapshot{
		Issue: "LEGION-208", Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Approval: dispatch.WorkflowApprovalBasis{Required: true, Approved: false},
		Plan: &dispatch.WorkflowPlan{ID: "selected", Tasks: []dispatch.WorkflowTask{
			{ID: "first", Role: "implementer", Type: "implementation"},
			{ID: "held", Role: "implementer", Type: "implementation"},
			{ID: "needs-approval", Role: "implementer", Type: "implementation"},
			{ID: "held-needs-approval", Role: "implementer", Type: "implementation"},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "first", Key: "first", Ready: true},
			{ID: "held", Key: "held", TeamRun: team, Attempt: "attempt-1", LaunchReady: true},
			{ID: "needs-approval", Key: "needs-approval"},
			{ID: "held-needs-approval", Key: "held-needs-approval", TeamRun: team, Attempt: "attempt-2"},
		},
	}
	facts, _, _ := taskGraphInputs(snapshot, taskIssueFacts{admitted: true, generation: 1}, team, time.Time{})
	want := []taskgraph.Action{
		{Kind: taskgraph.Launch, Task: "first"},
		{Kind: taskgraph.Launch, Task: "held", Attempt: "attempt-1"},
	}
	if got := taskgraph.Decide(facts); !slices.Equal(got, want) {
		t.Fatalf("while an unrelated draft awaits approval, native actions are %+v, want %+v", got, want)
	}
}
