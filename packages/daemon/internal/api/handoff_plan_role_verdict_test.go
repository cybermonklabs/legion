package api

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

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
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Step)
	seedEntry(t, h, key, "prober", 1)
}

func TestARoleOfThePlanReportsItsStepWithAVerdict(t *testing.T) {
	t.Parallel()
	t.Run("the prober's pass with its commit", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedProberStep(t, h)
		prober := newLiveClaim(t, h, "LEGION-208", "prober")
		takeTask(t, h, prober.token, "outbox:prober", "Probe the change.", 1, 1)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "every probe holds", Verdict: "pass", Commit: "bbccdd"}))
		assertIssuePhase(t, h, phase.Retro)
	})
	t.Run("the prober's completion with no verdict", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedProberStep(t, h)
		prober := newLiveClaim(t, h, "LEGION-208", "prober")
		takeTask(t, h, prober.token, "outbox:prober", "Probe the change.", 1, 1)
		refused(t, h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "every probe holds", Commit: "bbccdd"}),
			http.StatusBadRequest, "STEP_VERDICT_REQUIRED")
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
