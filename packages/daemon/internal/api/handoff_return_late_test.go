package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestALateFailNamingAStepOffItsTasksLineIsRefusedNotFailed(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	h, tester := lateFailOffItsLine(t)
	written := tester.report("test", 1)
	fail := func(returnTo *int) HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "the widget does not render", Verdict: "fail",
			Report: written, ReturnTo: returnTo}
	}

	refusedSaying(t, h.complete(fail(new(1))), http.StatusConflict, "RETURN_REFUSED",
		"returnTo is 1, and task a of LEGION-208 has no step that runs as testing now (its steps are implementer reviewer), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing")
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

func lateFailOffItsLine(t *testing.T) (*harness, liveClaim) {
	t.Helper()
	const root = "LEGION-208"
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	roles := plan.BuiltinRoles()
	give := func(version int, named ...string) {
		t.Helper()
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			v := record.PlanVersion{Issue: root, Generation: 1, Version: version, ArtifactID: planDoc, Source: record.PlanSourceOwner,
				GivenBy: rootArchitect208, GivenAt: time.Date(2026, 11, 20, 9, version, 0, 0, time.UTC)}
			task := record.PlanTask{Issue: root, Generation: 1, Task: "a", PlanVersion: version, BlockText: "Build the widget.", State: record.TaskWaiting}
			steps := make([]record.PlanStep, len(named))
			for i, role := range named {
				steps[i] = record.PlanStep{Issue: root, Generation: 1, Task: "a", Position: i + 1, Role: role, Type: roles[role].Type}
			}
			return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
		}); err != nil {
			t.Fatalf("seed version %d of the plan of %s: %v", version, root, err)
		}
	}
	give(2, "implementer", "reviewer", "tester")
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, root, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the place of task a of %s: %v", root, err)
	}
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 3})
	newLiveClaim(t, h, root, claim.RoleArchitect)
	seedEntry(t, h, root, claim.RoleTester, 1)
	ranStep(t, h, root, "a", 3, freshSessionToken(t, root, claim.RoleTester), false)
	give(3, "implementer", "reviewer")
	return h, newLiveClaim(t, h, root, claim.RoleTester)
}
