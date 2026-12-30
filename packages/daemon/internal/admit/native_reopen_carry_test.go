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

// An authorized reopen of an issue whose merged work verifies starts one next change that carries
// the plan in force, so only the requested work runs (R22: "Authorized reopen starts only the
// requested work."). The issue closed on its checks at generation 3. Its plan holds a, done,
// and x, waiting on a. A person's request starts the change at generation 4,
// and its plan holds a still done and x still waiting: a does not run again.
//
// The fault it catches is a next change that carries no plan (workflow.Engine.pendingVersion or
// carryVersion), under which generation 4 holds no a and no x.
func TestANativeReopenCarriesThePlanInForceSoOnlyTheRequestedWorkRuns(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-898"
	closed := record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "reopen carries the plan", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done,
		Generation: 3, Status: "done", DispatchStatus: "done", LastDispatchSeq: 15, ClosedOnChecksAt: new(fixedNow),
	}
	putIssue(t, pool, closed)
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
		verifying := closed
		verifying.Phase, verifying.OwnState, verifying.ClosedOnChecksAt = phase.Verifying, record.IssueVerifying, nil
		carry, err := admission.engine.ChangeCarry(ctx, tx, verifying)
		if err != nil {
			return err
		}
		started, err = admission.engine.StartRequestedChange(ctx, tx, root, workflow.Request{
			Requester: record.RequesterPerson, Person: "alice", Text: "Also handle the empty widget.",
		}, workflow.ChangePlace{Tree: root, Carry: carry})
		return err
	}); err != nil {
		t.Fatalf("start the authorized change of %s: %v", root, err)
	}
	if started == nil || started.Generation != 4 {
		t.Fatalf("the authorized reopen of %s started %+v, want one change at generation 4", root, started)
	}
	carried := storedPlanAt(t, pool, root, 4)
	if carried == nil {
		t.Fatalf("the change of %s at generation 4 holds no plan, want the plan in force carried", root)
	}
	a, heldA := carried.TaskOf("a")
	x, heldX := carried.TaskOf("x")
	t.Logf("the change's plan: a %s (held %t), x %s (held %t)", a.State, heldA, x.State, heldX)
	if !heldA || a.State != record.TaskDone || !heldX || x.State != record.TaskWaiting {
		t.Fatalf("the change of %s holds a %s (held %t) and x %s (held %t); want the plan in force carried: a done, x waiting",
			root, a.State, heldA, x.State, heldX)
	}
}
