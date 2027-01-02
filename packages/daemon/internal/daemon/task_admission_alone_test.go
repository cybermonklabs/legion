package daemon

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

func TestNativeSchedulerOnlyContinuesLaunchedLegacyProduction(t *testing.T) {
	t.Parallel()
	const team = "our-team"
	const untaken = "generated/production/1/default/untaken"
	const taken = "generated/production/1/default/taken"
	const retro = "generated/retro/1/default/taken"
	snapshot := dispatch.WorkflowSnapshot{
		Issue: "LEGION-208", Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Plan: &dispatch.WorkflowPlan{ID: "selected", Tasks: []dispatch.WorkflowTask{
			{ID: "test-main", Role: "tester", Type: "production"},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: untaken, Key: untaken, Role: "tester", Ready: true},
			{ID: taken, Key: taken, Role: "tester", Attempt: "taken", TeamRun: team, LaunchReady: true},
			{ID: "test-main", Key: "default/test-main", Ready: true},
			{ID: retro, Key: retro, Role: "retro", Attempt: "retro", TeamRun: team, LaunchReady: true},
		},
		Attempts: []dispatch.WorkflowAttempt{{ID: "taken", TaskKey: taken, TeamRun: team, Current: true,
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "held-worker"}}}},
	}
	want := []taskgraph.Action{
		{Kind: taskgraph.Launch, Task: taken, Attempt: "taken"},
		{Kind: taskgraph.Launch, Task: "default/test-main"},
		{Kind: taskgraph.Launch, Task: retro, Attempt: "retro"},
	}
	local := taskIssueFacts{admitted: true, generation: 1}
	facts, _, _ := taskGraphInputs(snapshot, local, team, time.Time{})
	if got := taskgraph.Decide(facts); !slices.Equal(got, want) {
		t.Fatalf("native task actions = %+v, want %+v", got, want)
	}

	snapshot.Open, snapshot.Status = false, "done"
	local.verifiedClose = true
	facts, _, _ = taskGraphInputs(snapshot, local, team, time.Time{})
	want = []taskgraph.Action{
		{Kind: taskgraph.Launch, Task: taken, Attempt: "taken"},
		{Kind: taskgraph.Launch, Task: retro, Attempt: "retro"},
	}
	if got := taskgraph.Decide(facts); !slices.Equal(got, want) {
		t.Fatalf("native task actions after close = %+v, want %+v", got, want)
	}
}

func TestUpgradeDoesNotFirstLaunchAnUnstartedLegacyProductionAttempt(t *testing.T) {
	t.Parallel()
	const team = "held-team"
	const generated = "generated/production/1/default/delivered"
	const taken = "taken-before-upgrade"
	snapshot := dispatch.WorkflowSnapshot{
		Issue: "LEGION-208", Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Plan: &dispatch.WorkflowPlan{ID: "selected"},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: generated, Key: generated, Role: "tester", Attempt: taken, TeamRun: team, LaunchReady: true},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: taken, TaskKey: generated, TeamRun: team, Current: true,
				Definition: dispatch.WorkflowTask{ID: generated, Role: "tester", Type: "production"}},
		},
	}
	local := taskIssueFacts{admitted: true, generation: 1}
	facts, _, _ := taskGraphInputs(snapshot, local, team, time.Time{})
	if got := taskgraph.Decide(facts); len(got) != 0 {
		t.Fatalf("the upgraded daemon scheduled work for the unstarted automatic tester: %+v", got)
	}

	next := snapshot
	next.Plan = &dispatch.WorkflowPlan{ID: "next-plan", Generation: 2, Tasks: []dispatch.WorkflowTask{
		{ID: "new-work", Role: "implementer", Type: "implementation"},
	}}
	next.Tasks = append(slices.Clone(snapshot.Tasks), dispatch.WorkflowTaskSlot{
		ID: "new-work", Key: "default/new-work", Role: "implementer", Ready: true,
	})
	facts, _, _ = taskGraphInputs(next, taskIssueFacts{admitted: true, generation: 2}, team, time.Time{})
	if got, want := taskgraph.Decide(facts), []taskgraph.Action{{Kind: taskgraph.Launch, Task: "default/new-work"}}; !slices.Equal(got, want) {
		t.Fatalf("the next change scheduled %+v, want only its new implementation %+v", got, want)
	}

	local.stoppedBy = snapshot.Issue
	facts, _, _ = taskGraphInputs(snapshot, local, team, time.Time{})
	want := []taskgraph.Action{{Kind: taskgraph.Release, Task: generated, Attempt: taken}}
	if got := taskgraph.Decide(facts); !slices.Equal(got, want) {
		t.Fatalf("stopping the issue schedules %+v, want %+v", got, want)
	}

	if slots := taskSlots(snapshot); len(slots) != 1 || slots[0].Attempt != taken || slots[0].Ready || slots[0].LaunchReady {
		t.Fatalf("the shared roster must keep custody without making the task ready: %+v", slots)
	}
	if !snapshot.Tasks[0].LaunchReady {
		t.Fatal("the shared roster changed the original Dispatch snapshot")
	}
}

func TestTheOwningTeamTakesBackOnlyAPlanTaskAnotherTeamReleased(t *testing.T) {
	t.Parallel()
	const (
		issue = "LEGION-208"
		team  = "team-run-ours"
	)
	planAttempt := func(id, teamIssue string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, Task: "@plan", TaskKey: "@plan", TeamRun: "run-" + id, TeamIssue: teamIssue}
	}
	snapshot := func(slot dispatch.WorkflowTaskSlot, attempts ...dispatch.WorkflowAttempt) dispatch.WorkflowSnapshot {
		slot.ID, slot.Key, slot.ReadinessRevision = "@plan", "@plan", 4
		return dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3, Open: true, Status: "in_progress", Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: true, BlockedBy: []string{}}, PlanTask: &slot, Attempts: attempts}
	}
	released := dispatch.WorkflowTaskSlot{ReleaseID: "release-1", Ready: true}
	admitted := taskIssueFacts{admitted: true, generation: 1}
	takePlan := []taskgraph.Action{{Kind: taskgraph.TakePlan}}
	selectDefault := []taskgraph.Action{{Kind: taskgraph.SelectDefault}}
	for _, tc := range []struct {
		name     string
		snapshot dispatch.WorkflowSnapshot
		local    taskIssueFacts
		want     []taskgraph.Action
	}{
		{name: "another team released the plan task", local: admitted, want: takePlan,
			snapshot: snapshot(released, planAttempt("ours-before", ""), planAttempt("outside", "OTHER-7"))},
		{name: "the last holder was another team after its own take", local: admitted, want: takePlan,
			snapshot: snapshot(released, planAttempt("ours-before", issue), planAttempt("outside", "OTHER-7"))},
		{name: "control: the own team released the plan task last", local: admitted, want: selectDefault,
			snapshot: snapshot(released, planAttempt("outside", "OTHER-7"), planAttempt("ours", issue))},
		{name: "control: nobody ever took the plan task", local: admitted, want: selectDefault,
			snapshot: snapshot(dispatch.WorkflowTaskSlot{Ready: true})},
		{name: "another team holds the plan task", local: admitted,
			snapshot: snapshot(dispatch.WorkflowTaskSlot{Attempt: "outside", TeamRun: "run-outside"}, planAttempt("outside", "OTHER-7"))},
		{name: "a released plan task of an issue without an admission slot", local: taskIssueFacts{generation: 1},
			snapshot: snapshot(released, planAttempt("outside", "OTHER-7"))},
		{name: "a saved take of the own plan task before its grant was recorded", local: taskIssueFacts{admitted: true, generation: 1, planTakeSaved: true},
			snapshot: snapshot(dispatch.WorkflowTaskSlot{Attempt: "ours", TeamRun: team}, planAttempt("ours", "")),
			want:     []taskgraph.Action{{Kind: taskgraph.TakePlan}, {Kind: taskgraph.SelectDefault}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts, _, _ := taskGraphInputs(tc.snapshot, tc.local, team, time.Time{})
			if got := taskgraph.Decide(facts); !slices.Equal(got, tc.want) {
				t.Fatalf("the plan task %+v decided %+v, want %+v (facts %+v)", *tc.snapshot.PlanTask, got, tc.want, facts)
			}
		})
	}
}

func TestUnheldReadyWorkWaitsForTheRunThatHoldsThePlanTask(t *testing.T) {
	t.Parallel()
	const (
		issue = "LEGION-209"
		team  = "team-run-ours"
	)
	snapshot := func(holder string) dispatch.WorkflowSnapshot {
		return dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3, Open: true, Status: "in_progress", Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: true, BlockedBy: []string{}},
			PlanTask:  &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: "plan-" + holder, TeamRun: holder, ReadinessRevision: 4},
			Attempts:  []dispatch.WorkflowAttempt{{ID: "plan-" + holder, Task: "@plan", TaskKey: "@plan", TeamRun: holder, Current: true}},
			Plan:      &dispatch.WorkflowPlan{ID: "plan-1", Source: "owner"},
			Tasks:     []dispatch.WorkflowTaskSlot{{ID: "work", Key: "work", Role: "implementer", Ready: true, ReadinessRevision: 2}},
		}
	}
	launchesWork := func(facts taskgraph.Issue) bool {
		return slices.ContainsFunc(taskgraph.Decide(facts), func(action taskgraph.Action) bool {
			return action.Kind == taskgraph.Launch && action.Task == "work"
		})
	}
	for _, tc := range []struct {
		name   string
		holder string
		team   string
		want   bool
	}{
		{name: "another team's run holds the plan task", holder: "run-outside", team: team},
		{name: "control: the own team's run holds the plan task", holder: team, team: team, want: true},
		{name: "control: an issue with no local team run", holder: "run-outside", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts, _, _ := taskGraphInputs(snapshot(tc.holder), taskIssueFacts{admitted: true, generation: 1}, tc.team, time.Time{})
			if got := launchesWork(facts); got != tc.want {
				t.Fatalf("with the plan task held by %q, the team run %q launches the unheld ready task: %t, want %t (facts %+v)",
					tc.holder, tc.team, got, tc.want, facts)
			}
		})
	}
	t.Run("control: a denial is not a custody refusal", func(t *testing.T) {
		t.Parallel()
		if taskCustodyRefusal(&dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}) {
			t.Fatal("the daemon takes a 403 denial of a take as a custody refusal")
		}
	})
	t.Run("control: a stale take is still a custody refusal", func(t *testing.T) {
		t.Parallel()
		if !taskCustodyRefusal(&dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}) {
			t.Fatal("the daemon no longer takes a 409 answer to a take as a custody refusal")
		}
	})
}
