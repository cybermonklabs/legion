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

// Dispatch accepts a verified close after the plan's work is delivered. R22 allows the person's
// reopen to start the requested change without restarting the completed tasks.
func TestANativeReopenCarriesThePlanInForceSoOnlyTheRequestedWorkRuns(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-898"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "reopen carries the plan", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
		OwnState: record.IssueVerifying, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 15,
	})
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
		for _, defect := range open {
			if defect.Kind == record.DefectKindRequest {
				requests = append(requests, defect)
			}
		}
	})
	if len(requests) != 1 || requests[0].Person != "alice" || requests[0].CarriedBy != started.Generation {
		t.Fatalf("the next change of %s at generation %d carries the requests %+v, want alice's request alone, carried by it",
			root, started.Generation, requests)
	}
	for _, start := range startsOf(t, pool, root) {
		switch start.role {
		case claim.RoleImplementer, claim.RoleReviewer:
			t.Fatalf("reopening %s queued %+v for the completed plan, want only the requested change", root, start)
		}
	}
	if carried := storedPlanAt(t, pool, root, 4); carried != nil {
		for _, task := range carried.Tasks {
			if task.State != record.TaskDone {
				t.Fatalf("the next change of %s holds task %s at %s, want no task of the plan in force run again", root, task.Task, task.State)
			}
		}
	}
}
