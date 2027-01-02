package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
// Dispatch accepts a verified close after the plan's work is delivered. R22 allows the person's
// reopen to start the requested change without restarting the completed tasks.
func TestANativeReopenAfterVerifiedCloseStartsOnlyTheRequestedWork(t *testing.T) {
=======
// An authorized reopen of an issue whose merged work verifies starts one next change that carries
// the plan in force, so only the requested work runs (R22: "Authorized reopen starts only the
// requested work."). The issue closed on its checks at generation 3. Its plan holds a, done,
// and x, waiting on a. A person's request starts the change at generation 4,
// and its plan holds a still done and x still waiting: a does not run again.
//
// The fault it catches is a next change that carries no plan (workflow.Engine.pendingVersion or
// carryVersion), under which generation 4 holds no a and no x.
func TestANativeReopenCarriesThePlanInForceSoOnlyTheRequestedWorkRuns(t *testing.T) {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
		{Issue: root, Generation: 3, Task: "x", PlanVersion: 1, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskDone,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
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
	verified := fixedNow
	apply(t, pool, admission, "verified-close", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 16, Type: "issue.closed",
		Status: record.DoneStatus, StatusChanged: true, Title: "reopen carries the plan", Rank: "A", HandedOver: true, VerifiedCloseAt: &verified}, admission.engine)
	if closed := issue(t, pool, root); closed.ClosedOnChecksAt == nil || closed.Generation != 3 || closed.Phase != phase.Done {
		t.Fatalf("Dispatch's verified close left %s in %s at generation %d with verified close %v, want generation 3 closed on its checks",
			root, closed.Phase, closed.Generation, closed.ClosedOnChecksAt)
	}
	reopen := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 17, Type: "issue.updated", Status: "todo", Title: "reopen carries the plan",
		Rank: "A", HandedOver: true, PersonActor: "alice", StatusChanged: true}
	if _, err := applyRankedFact(t, intake.WithTaskRootReopen(context.Background(), root, 17), pool, "dispatch", "reopen", reopen, admission.engine, admission); err != nil {
		t.Fatalf("apply the reopen of %s: %v", root, err)
	}
	started := issue(t, pool, root)
	if started.Generation != 4 || started.NextChange != 4 {
		t.Fatalf("the authorized reopen of %s left generation %d, next change %d; want one next change at generation 4",
			root, started.Generation, started.NextChange)
	}
	var requests []record.Defect
	inTx(t, pool, func(tx pgx.Tx) {
		open, err := record.NewStore().OpenDefects(t.Context(), tx, root)
		if err != nil {
			t.Fatalf("read the open defects of %s: %v", root, err)
		}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		for _, defect := range open {
			if defect.Kind == record.DefectKindRequest {
				requests = append(requests, defect)
			}
		}
	})
	if len(requests) != 1 || requests[0].Person != "alice" || requests[0].CarriedBy != started.Generation {
		t.Fatalf("the next change of %s at generation %d carries the requests %+v, want alice's request alone, carried by it",
			root, started.Generation, requests)
=======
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
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}
	for _, start := range startsOf(t, pool, root) {
		switch start.role {
		case claim.RoleImplementer, claim.RoleReviewer:
			t.Fatalf("reopening %s queued %+v for the completed plan, want only the requested change", root, start)
		}
	}
	if carried := storedPlanAt(t, pool, root, 4); carried != nil {
		t.Fatalf("the next change of %s has a plan before its requested work is planned: %+v", root, carried.Version)
	}
}
