package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func twoRunningTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.Issue {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for i, task := range []string{"a", "b", "c"} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
		for position, role := range []string{"implementer", "reviewer", "tester"} {
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task, Position: position + 1, Role: role,
				Type: roles[role].Type, Agent: claim.Agent(role + "-" + task)})
		}
	}
	tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: "z", PlanVersion: 1, BlockText: "Do z.",
		State: record.TaskWaiting, Needs: []string{"a", "b", "c"}})
	steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: "z", Position: 1, Role: "implementer",
		Type: roles["implementer"].Type, Agent: "implementer-z"})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		if err := store.PutPlan(t.Context(), tx, v, tasks, steps); err != nil {
			return err
		}
		return store.StopTask(t.Context(), tx, storedTaskID(t, tx, store, key, generation, "c"), "the owner stopped it")
	})
	standAsRows(t, pool, key)
	read := issueRecord(t, pool, key)
	if read == nil {
		t.Fatalf("premise: %s is not recorded", key)
	}
	var running []claim.Role
	for _, step := range read.Running {
		running = append(running, step.Role)
	}
	if want := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}; !slices.Equal(running, want) || len(OpenStepsOf(*read)) != 2 {
		t.Fatalf("premise: %s reads the running steps %+v, want the implementer's and the reviewer's, each taking work", key, read.Running)
	}
	return *read
}

func TestTheIdleReleaseTakesNoClaimOfARunningStep(t *testing.T) {
	t.Parallel()
	view := idleChild()
	view.Planned = true
	view.Running = []pods.RunningRow{
		{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
		{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
	}
	implementer := view.Claims[0]
	liveOf := func(role claim.Role, due bool) pods.IdleClaim {
		c := implementer
		c.Role, c.Token = role, wakeTokenOf(t, view.Issue, role)
		c.WorkTask, c.WorkRole, c.WorkPhase = "", "", ""
		if role == claim.RoleImplementer {
			c.WorkTask, c.WorkRole, c.WorkPhase = "a", role, phase.Implementing
		} else if role == claim.RoleReviewer {
			c.WorkTask, c.WorkRole, c.WorkPhase = "b", role, phase.Reviewing
		}
		if due {
			c.ActivityNextReminderAt = idleNow.Add(-time.Minute)
		}
		return c
	}
	for _, tc := range []struct {
		name string
		due  claim.Role
		want IdleHold
	}{
		{"the implementer's reminder is due", claim.RoleImplementer, IdleHoldReminder},
		{"the reviewer's reminder is due", claim.RoleReviewer, IdleHoldReminder},
		{"the tester's reminder is due", claim.RoleTester, IdleHoldNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := view
			v.Claims = nil
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester} {
				v.Claims = append(v.Claims, liveOf(role, role == tc.due))
			}
			got := IdleRelease(v, idleNow, idlePeriod, runtime.PodImageConfigured, false)
			if got.Hold != tc.want || got.Release != (tc.want == IdleHoldNone) {
				t.Fatalf("the idle release = %+v, want the hold %s (a release where none)", got, tc.want)
			}
		})
	}
}

func TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole(t *testing.T) {
	t.Parallel()
	row := func(kind string, position int, role string, at int) []pods.RunningRow {
		key := ""
		if role == "acceptance" {
			key = "owner"
		}
		return []pods.RunningRow{{Task: "a", Kind: kind, Position: position, Role: role, Key: key, At: at}}
	}
	step := func(position int, role string) []pods.RunningRow { return row("step", position, role, position) }
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		heldFrom phase.Phase
		rows     []pods.RunningRow
		want     claim.Role
	}{
		{name: "admitted", at: phase.Admitted},
		{name: "awaiting a person", at: phase.AwaitingPerson, rows: step(1, "planner")},
		{name: "awaiting its children", at: phase.AwaitingChildren, rows: step(2, "implementer")},
		{name: "planning", at: phase.Planning, rows: step(1, "planner"), want: claim.RolePlanner},
		{name: "implementing", at: phase.Implementing, rows: step(2, "implementer"), want: claim.RoleImplementer},
		{name: "testing", at: phase.Testing, rows: step(3, "tester"), want: claim.RoleTester},
		{name: "reviewing", at: phase.Reviewing, rows: step(4, "reviewer"), want: claim.RoleReviewer},
		{name: "a step of the deployment", at: phase.Step, rows: step(5, "checker"), want: "checker"},
		{name: "accepting", at: phase.Accepting, rows: step(6, "acceptance")},
		{name: "retro", at: phase.Retro, rows: row("retro", 0, "implementer", 2), want: claim.RoleImplementer},
		{name: "merging", at: phase.Merging, rows: row("merge", 0, "", 0), want: claim.RoleMerger},
		{name: "verifying", at: phase.Verifying, rows: row("merge", 0, "", 0)},
		{name: "done", at: phase.Done},
		{name: "held by a failed claim", at: phase.Held, heldFrom: phase.Implementing, rows: step(2, "implementer")},
		{name: "held for an escalation", at: phase.Held, heldFrom: phase.Step, rows: step(5, "checker")},
		{name: "held from its retro by a failed claim", at: phase.Held, heldFrom: phase.Retro, rows: row("retro", 0, "implementer", 2)},
		{name: "held for its stopped task", at: phase.Held, heldFrom: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.rows {
				tc.rows[i].Held = tc.at == phase.Held
			}
			issue := record.IssueStanding("LEGION-208", pods.StepStanding{Phase: tc.at, HeldFrom: tc.heldFrom, Planned: true, Running: tc.rows})
			var got []claim.Role
			for _, step := range OpenStepsOf(issue) {
				got = append(got, step.Role)
			}
			var want []claim.Role
			if tc.want != "" {
				want = []claim.Role{tc.want}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the steps that take work of an issue at %s (held from %q) are of the roles %v, want %v", tc.at, tc.heldFrom, got, want)
			}
		})
	}
}
