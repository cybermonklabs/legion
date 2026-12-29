package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An authorized reopen of a verified-closed issue starts one next change. The plan carried
// into it keeps the old completed task marked as ended without a merge, and its dependent
// task still waiting.
func TestANativeReopenCarriesThePlanInForceSoOnlyTheRequestedWorkRuns(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-898"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "reopen carries the plan", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
		OwnState: record.IssueVerifying, Generation: 3, ClosedOnChecksAt: new(fixedNow),
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, LastDispatchSeq: 15,
	})
	version := record.PlanVersion{Issue: root, Generation: 3, Version: 1, ArtifactID: pathsArtifact, Source: record.PlanSourceOwner,
		GivenBy: architectClaim(t, root), GivenAt: fixedNow.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: root, Generation: 3, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskDone,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		{Issue: root, Generation: 3, Task: "x", PlanVersion: 1, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: root, Generation: 3, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: root, Generation: 3, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		{Issue: root, Generation: 3, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.DeletePlan(t.Context(), tx, root, 3); err != nil {
			t.Fatalf("clear the seeded plan of %s: %v", root, err)
		}
		if err := records.PutPlan(t.Context(), tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatalf("seed the plan in force of %s: %v", root, err)
		}
	})
	var started *record.Issue
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		var err error
		started, err = admission.engine.StartRequestedChange(ctx, tx, root, workflow.Request{
			Requester: record.RequesterPerson, Person: "alice", Text: "Also handle the empty widget.",
		}, workflow.ChangePlace{Tree: root})
		return err
	}); err != nil {
		t.Fatalf("start the authorized change of %s: %v", root, err)
	}
	if started == nil || started.Generation != 4 || started.NextChange != 4 || started.Tree != root {
		t.Fatalf("the authorized reopen of %s started %+v, want its own next change at generation 4", root, started)
	}
	carried := storedPlanAt(t, pool, root, 4)
	if carried == nil {
		t.Fatalf("the change of %s at generation 4 holds no plan, want the plan in force carried", root)
	}
	a, heldA := carried.TaskOf("a")
	x, heldX := carried.TaskOf("x")
	if !heldA || a.State != record.TaskDone || !a.EndedUnmerged || !heldX || x.State != record.TaskWaiting {
		t.Fatalf("the carried plan of %s holds a %s (present %t, ended unmerged %t), x %s (present %t), want a done and ended unmerged, x waiting",
			root, a.State, heldA, a.EndedUnmerged, x.State, heldX)
	}
}
