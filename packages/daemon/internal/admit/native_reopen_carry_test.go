package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The next change carries the retained plan at a verified close. Its completed
// work stays done and the older plan's waiting entry keeps its dependency.
func TestANativeReopenCarriesThePlanInForceSoOnlyTheRequestedWorkRuns(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root, reopenSeq = "LEGION-898", 16
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "reopen carries the plan", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
		Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: reopenSeq - 1,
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
	ctx := intake.WithTaskRootReopen(pg.InClass(t.Context(), pg.ClassFacts), root, reopenSeq)
	if err := store.Transact(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		records := record.NewStore()
		verifying, err := records.Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		if verifying == nil {
			t.Fatalf("the verifying issue %s is missing before reopen", root)
		}
		carry, err := admission.engine.ChangeCarry(ctx, tx, *verifying)
		if err != nil {
			return err
		}
		if carry == nil {
			t.Fatalf("the verifying issue %s held no pending plan to carry", root)
		}
		// Supply the verified close and the authorized Todo after capturing the pending plan.
		closed := *verifying
		closed.OwnState = record.IssueDone
		closed.ClosedOnChecksAt = new(fixedNow)
		closed.Status, closed.DispatchStatus = "todo", "todo"
		closed.LastDispatchSeq, closed.TodoMoveSeq = reopenSeq, reopenSeq
		if err := records.PutStanding(ctx, tx, closed, record.PhaseCopy{Phase: phase.Done}); err != nil {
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
	if move := started.Readmitted(); move == nil || move.Issue != root || move.Seq != reopenSeq {
		t.Fatalf("the change of %s recorded readmission %+v, want its authorized move at %d", root, move, reopenSeq)
	}
	carried := storedPlanAt(t, pool, root, 4)
	if carried == nil {
		t.Fatalf("the change of %s at generation 4 holds no plan, want the plan in force carried", root)
	}
	if carried.Version.Generation != 4 || carried.Version.ArtifactID != version.ArtifactID ||
		carried.Version.Version != version.Version || carried.Version.GivenBy != version.GivenBy || len(carried.Tasks) != len(tasks) {
		t.Fatalf("the carried plan has version %+v and %d tasks, want its original owner version at generation 4 with %d tasks",
			carried.Version, len(carried.Tasks), len(tasks))
	}
	a, heldA := carried.TaskOf("a")
	x, heldX := carried.TaskOf("x")
	t.Logf("the change's plan: a %s (held %t), x %s (held %t)", a.State, heldA, x.State, heldX)
	if !heldA || a.State != record.TaskDone || !heldX || x.State != record.TaskWaiting {
		t.Fatalf("the change of %s holds a %s (held %t) and x %s (held %t); want the plan in force carried: a done, x waiting",
			root, a.State, heldA, x.State, heldX)
	}
	if !slices.Equal(x.Needs, []string{"a"}) {
		t.Fatalf("the carried task x needs %v, want it to still need a", x.Needs)
	}
}
