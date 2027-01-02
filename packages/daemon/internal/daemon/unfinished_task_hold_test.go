package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheEndOfATurnSaysWhichTaskTheLaunchersAgentBegan(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	next := first
	next.Attempt, next.BindingID = "attempt-2", "binding-2"
	rows := []store.SavedTaskLaunch{first, next}
	runs := silentRuns(token, rows...)
	runs.AgentStateTold(token, "actor-8", 1, shimwire.LauncherChild{Generation: startTaskGeneration,
		Agent: &shimwire.LauncherAgent{Session: startTaskSession, Conversation: startTaskSession}})
	c := supervise.Claim{Token: token, Issue: startTaskIssue, Role: claim.RoleImplementer, Generation: startTaskGeneration,
		Session: startTaskSession, State: supervise.StateIdle, Locator: actorLocator(token, startTaskIssue, "actor-8", claim.RoleImplementer)}
	ends := &taskEnds{}
	working := dispatch.WorkflowAttempt{ID: next.Attempt, TaskKey: "build", TeamRun: "team-1", Current: true}
	reported := dispatch.WorkflowAttempt{ID: first.Attempt, TaskKey: "build", TeamRun: "team-1", Current: true, Report: &report.Receipt{
		ID: "report-1", Issue: first.Issue, Run: first.Attempt, Launch: first.Launch, Session: first.Session, Status: report.Accepted}}
	ends.read(dispatch.WorkflowSnapshot{Issue: startTaskIssue, Attempts: []dispatch.WorkflowAttempt{reported, working}}, rows)
	for _, step := range []struct {
		turn       string
		generation uint64
		worked     []store.SavedTaskLaunch
		state      supervise.ClaimState
		holds      bool
	}{
		{"turn-1", startTaskGeneration, []store.SavedTaskLaunch{first}, supervise.StateIdle, false},
		{"turn-1", startTaskGeneration, []store.SavedTaskLaunch{first}, supervise.StateWorking, true},
		{"turn-2, which reported one task and began the next", startTaskGeneration, []store.SavedTaskLaunch{next, first}, supervise.StateIdle, true},
		{"a late turn of the run before", startTaskGeneration - 1, []store.SavedTaskLaunch{first}, supervise.StateIdle, true},
	} {
		ended := silentEnd(nil)
		ended.Generation, ended.End.Turn = step.generation, step.turn
		for _, launch := range step.worked {
			ended.End.Launches = append(ended.End.Launches, shimwire.LauncherTaskLaunch{TaskLaunch: launch.TaskLaunch, BindingID: launch.BindingID})
		}
		if err := runs.TurnEnded(t.Context(), token, "actor-8", ended); err != nil {
			t.Fatal(err)
		}
		c.State = step.state
		if got := unfinishedTask(c, runs, ends); got != step.holds {
			t.Fatalf("%s after %s the agent holds its actor: %t, want %t", step.state, step.turn, got, step.holds)
		}
	}
}

func TestTheTaskReconcileReadsWhetherEachOpenLaunchsTaskEnded(t *testing.T) {
	t.Parallel()
	launch := func(attempt, task string) store.SavedTaskLaunch {
		row := store.SavedTaskLaunch{Claim: "legion-legion-legion-208-implementer", Session: "ses-1", ProcessGeneration: 3}
		row.Issue, row.Task, row.Attempt, row.Launch, row.TeamRun = "LEGION-208", task, attempt, 1, "team-1"
		return row
	}
	receipt := func(row store.SavedTaskLaunch, status string) *report.Receipt {
		return &report.Receipt{ID: "report-" + row.Attempt, Issue: row.Issue, Run: row.Attempt, Launch: row.Launch, Session: row.Session, Status: status}
	}
	working, reported, returned, replaced, cancelled, unread :=
		launch("a-working", "build"), launch("a-reported", "test"), launch("a-returned", "review"),
		launch("a-replaced", "plan"), launch("a-cancelled", "docs"), launch("a-unread", "lint")
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-208",
		Tasks: []dispatch.WorkflowTaskSlot{{Key: "docs", TeamRun: "team-1", Cancelled: true}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: working.Attempt, Current: true},
			{ID: reported.Attempt, Current: true, Report: receipt(reported, report.Accepted)},
			{ID: returned.Attempt, Current: true, Report: receipt(returned, report.Returned)},
			{ID: replaced.Attempt},
			{ID: cancelled.Attempt, Current: true},
		}}
	ends := &taskEnds{}
	for _, row := range []store.SavedTaskLaunch{working, reported} {
		if ends.ended(row.TaskLaunch) {
			t.Fatalf("the launch of %s reads ended before the reconcile read its issue", row.Attempt)
		}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{working, reported, returned, replaced, cancelled, unread})
	for _, tc := range []struct {
		row   store.SavedTaskLaunch
		ended bool
		why   string
	}{
		{row: working, why: "its attempt is current and Dispatch holds no report of it"},
		{row: reported, ended: true, why: "Dispatch took its report"},
		{row: returned, why: "Dispatch returned its report, so the task goes on"},
		{row: replaced, ended: true, why: "another attempt replaced its attempt"},
		{row: cancelled, ended: true, why: "its task left the plan"},
		{row: unread, why: "the snapshot holds no attempt of it"},
	} {
		if got := ends.ended(tc.row.TaskLaunch); got != tc.ended {
			t.Errorf("the launch of %s reads ended %t, want %t: %s", tc.row.Attempt, got, tc.ended, tc.why)
		}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{reported})
	if !ends.ended(working.TaskLaunch) {
		t.Error("a launch the reconcile no longer reads as open, whose process ended, still reads as unfinished")
	}
}
