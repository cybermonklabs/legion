package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A tester's completion can reach the route after a later plan version removed the tester's step
// from its task. LEGION-208 stands at task a's implementing step; the tester's ended run sends a
// completion naming returnTo 1. It names no step the task can return from, so the route answers
// RETURN_REFUSED without a move. The same completion without returnTo has a new key and is taken
// on the tester's own row. A 500 would instead answer every retry of the same completion alike.
func TestALateFailNamingAStepOffItsTasksLineIsRefusedNotFailed(t *testing.T) {
	const root = "LEGION-208"
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 3})
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	roles := plan.BuiltinRoles()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		store := record.NewStore()
		v := record.PlanVersion{Issue: root, Generation: 1, Version: 3, ArtifactID: planDoc, Source: record.PlanSourceOwner,
			GivenBy: architect.token, GivenAt: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
		task := record.PlanTask{Issue: root, Generation: 1, Task: "a", PlanVersion: 3, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: root, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: roles["implementer"].Type},
			{Issue: root, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: roles["reviewer"].Type},
		}
		if err := store.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		return store.MoveTask(ctx, tx, root, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", root, err)
	}
	seedEntry(t, h, root, claim.RoleTester, 1)
	tester := newLiveClaim(t, h, root, claim.RoleTester)
	written := tester.writeHandoff("test", 1)
	fail := func(returnTo *int) HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "the widget does not render",
			Commit: headSHA, HandoffID: written, HandoffVersion: 1, ReturnTo: returnTo}
	}

	refusedSaying(t, h.complete(fail(new(1))), http.StatusConflict, "RETURN_REFUSED",
		"returnTo is 1, and task a of LEGION-208 has no step that runs as testing now (its steps are implementer reviewer), so this completion names no step of the task to return to; send the completion again without returnTo; this completion moved nothing")
	if got := recordedChild(t, h, root); got == nil || got.Phase != phase.Implementing {
		t.Fatalf("%s once the fail was refused = %#v, want it still in implementing", root, got)
	}

	if again := h.complete(fail(nil)); again.Code != http.StatusOK {
		t.Fatalf("the same fail with no returnTo = %d %s, want 200: it is the report of the run the daemon ended", again.Code, again.Body)
	}
	if got := recordedChild(t, h, root); got == nil || got.Phase != phase.Implementing {
		t.Fatalf("%s once the fail was taken = %#v, want it still in implementing: the report moves nothing", root, got)
	}
}
