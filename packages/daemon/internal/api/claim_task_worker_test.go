package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// implementersOfTwoTasks records LEGION-209, a child of LEGION-208, standing in implementing at
// generation 1, whose plan holds tasks a and b, each `implementer`, a's step under the agent impl-a
// and b's under impl-b, and c, `tester`, which needs both and waits. b runs at its implementer's
// step, and so does a where aRuns; otherwise a waits.
func implementersOfTwoTasks(t *testing.T, h *harness, aRuns bool) {
	t.Helper()
	const root, key = "LEGION-208", "LEGION-209"
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	parent := root
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	running := []string{"b"}
	if aRuns {
		running = []string{"a", "b"}
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, task := range running {
			if err := records.MoveTask(ctx, tx, key, 1, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
}

// A request that names a claim by its issue and role reaches the agent of one task's step: on
// LEGION-209, whose plan's tasks a and b each run a step of the implementer under agents of their
// own (implementersOfTwoTasks), the operator's spawn of the implementer that names no task, and
// the controller's retry of the implementer that names neither a task nor a claim, are refused
// 409, naming tasks a and b, and launch nothing; the spawn that names task b launches b's agent
// impl-b. Where b alone runs a step of the implementer, the spawn that names no task launches
// impl-b, the agent of that one step.
//
// The fault it catches is a request by role read from the role's phases row (its control:
// workerToken reading the plan of several tasks as none, record.ClaimsByTask(stored) && false,
// under which each request reaches the implementer's own claim, which works no step of the plan).
func TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask(t *testing.T) {
	implB, err := claim.AgentToken(testProject, "LEGION-209", "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		aRuns    bool
		planTask string
		// controller asks the controller's retry in place of the operator's spawn.
		controller bool
		// refused says the request is refused 409 naming tasks a and b; else it launches impl-b.
		refused bool
	}{
		{name: "the spawn of a role two tasks run a step of, naming no task", aRuns: true, refused: true},
		{name: "the controller's retry of a role two tasks run a step of", aRuns: true, controller: true, refused: true},
		{name: "the spawn naming task b", aRuns: true, planTask: "b"},
		{name: "the spawn while b alone runs a step of the role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := retryHarness(t)
			implementersOfTwoTasks(t, h, tc.aRuns)

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209",
				Role: claim.RoleImplementer, Prompt: "role prompt", PlanTask: tc.planTask})
			if tc.controller {
				recorder = h.request(http.MethodPost, "/legion/v1/agents/retry",
					ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil)
			}

			if tc.refused {
				if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "tasks a, b of LEGION-209") {
					t.Fatalf("%s = %d %s, want 409 naming tasks a, b", tc.name, recorder.Code, recorder.Body)
				}
				if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 0 {
					t.Fatalf("%s launched %+v, want nothing", tc.name, spawns)
				}
				return
			}
			if recorder.Code != http.StatusCreated {
				t.Fatalf("%s = %d, want 201; body %s", tc.name, recorder.Code, recorder.Body)
			}
			var got OperatorClaim
			decodeInto(t, recorder, &got)
			if got.Token != implB {
				t.Fatalf("%s spawned %s, want b's agent %s", tc.name, got.Token, implB)
			}
		})
	}
}
