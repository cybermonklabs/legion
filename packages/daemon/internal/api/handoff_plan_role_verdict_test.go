package api

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seedProberStep records LEGION-208, at generation 1, at the step of prober under the owner's plan
// `implementer prober`, whose role block defines prober of the type testing: the implementer's
// step is done and task a stands at step 2, which the agent prober runs. The store writes the plan
// directly, as register_plan would store it.
func seedProberStep(t *testing.T, h *harness) {
	t.Helper()
	const key = "LEGION-208"
	ctx, records := context.Background(), record.NewStore()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and probe the widget.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "prober", Type: plan.TypeTesting, Agent: "prober"},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{{Issue: key, Generation: 1, Role: "prober", PlanVersion: 1,
			Type: plan.TypeTesting, Prompt: "# Prober\n\nProbe the change."}}); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Step)
}

// A role the issue's plan defines reports its step as a role of the deployment does, by the role's
// grammar alone (claim.IsDeploymentRole: a role outside Legion's six): the prober's verdict pass,
// with the commit it read, is taken, and its step moves the task on to the retro; its completion
// with no verdict is refused STEP_VERDICT_REQUIRED, and nothing moves; and a role of Legion's but
// the tester, the implementer, is still refused a verdict (VERDICT_ROLE_FORBIDDEN).
//
// The controls, run by hand: with deploymentRole false the prober's pass is refused
// VERDICT_ROLE_FORBIDDEN and its completion with no verdict is taken; with the VERDICT_ROLE_FORBIDDEN
// check taken out the implementer's verdict is taken.
func TestARoleOfThePlanReportsItsStepWithAVerdict(t *testing.T) {
	t.Run("the prober's pass with its commit", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedProberStep(t, h)
		prober := newLiveClaim(t, h, "LEGION-208", "prober")
		completion(t, h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "every probe holds", Verdict: "pass", Commit: "bbccdd"}))
		assertIssuePhase(t, h, phase.Retro)
	})
	t.Run("the prober's completion with no verdict", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedProberStep(t, h)
		prober := newLiveClaim(t, h, "LEGION-208", "prober")
		refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "every probe holds", Commit: "bbccdd"}),
			http.StatusBadRequest, "STEP_VERDICT_REQUIRED", "a step of the role prober reports the verdict pass or fail; nothing was recorded")
		assertIssuePhase(t, h, phase.Step)
	})
	t.Run("the implementer's verdict", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedIssueAt(t, h, "LEGION-208", phase.Implementing)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Verdict: "pass", Commit: "bbccdd"}),
			http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")
		assertIssuePhase(t, h, phase.Implementing)
	})
}
