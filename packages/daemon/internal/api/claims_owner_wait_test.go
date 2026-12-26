package api

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestOwnerAcceptanceWaitUsesTheCurrentIssueGeneration(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, key, phase.Planning)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	owner.betweenTurns(t)

	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: testProject, Title: key, Generation: 2, Status: "in_progress",
	}, phase.Accepting)
	if got := owner.claimNow(t).ServingRun(); got != 1 {
		t.Fatalf("the architect serves generation %d, want it still serving generation 1", got)
	}
	if got := owner.task(t); got.Task == "" || got.DeliveryID != "" {
		t.Fatalf("task answer while serving generation 1 = %+v, want current acceptance with no delivery id", got)
	}

	wait := declareWorkerWait(t, owner, "the reported result")
	if wait.Generation != 2 || wait.Claim != owner.token {
		t.Fatalf("declaration = %+v, want the architect's acceptance in generation 2", wait)
	}
	if got := owner.task(t); got != (taskAnswer{}) {
		t.Fatalf("task answer with a current wait = %+v, want no task", got)
	}
}

func TestOwnerAcceptanceWaitUsesTheTaskThatTheDaemonOffers(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newEntryHarness(t)
	acceptance := func(id string, worker claim.Agent) ownerActTaskSeed {
		return ownerActTaskSeed{id: id, state: record.TaskRunning, place: 2, steps: []struct {
			role, key string
			typ       plan.Type
			agent     claim.Agent
		}{
			{role: "implementer", typ: plan.TypeImplementation, agent: worker},
			{role: "acceptance", key: "owner", typ: plan.TypeReview},
		}}
	}
	seedOwnerActPlan(t, h, key, acceptance("a", "implementer"), acceptance("b", "implementer-2"),
		ownerActTaskSeed{id: "join", needs: []string{"a", "b"}})
	seedIssueAt(t, h, key, phase.Accepting)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	owner.betweenTurns(t)
	ranStep(t, h, key, "a", 2, owner.token, true)
	ranStep(t, h, key, "b", 2, owner.token, true)
	reportedStep(t, h, key, claim.RoleImplementer, 1, implementedHead)
	if latest := storedWorkerRun(t, owner); latest.Ref.Task().String() != "b" || latest.Mark != record.RunOpen {
		t.Fatalf("newest open run = %+v, want task b", latest)
	}
	if got := owner.task(t); !strings.Contains(got.Task, implementedHead) || got.DeliveryID != "" {
		t.Fatalf("task answer = %+v, want task a's acceptance after commit %s", got, implementedHead)
	}

	wait := declareWorkerWait(t, owner, "the result for task a")
	if wait.Task != "a" || wait.Position != 2 || wait.Attempt != 1 {
		t.Fatalf("declaration = %+v, want task a, step 2, attempt 1", wait)
	}
	if latest := storedWorkerRun(t, owner); latest.Wait != nil {
		t.Fatalf("task b's wait = %+v, want no declaration on the other acceptance", latest.Wait)
	}
	if view := owner.owed(t).Wait; view == nil || view.ID != wait.ID {
		t.Fatalf("owed wait = %+v, want the declaration for task a", view)
	}
	if got := owner.task(t); got != (taskAnswer{}) {
		t.Fatalf("task answer with a wait on task a = %+v, want no task", got)
	}
}
