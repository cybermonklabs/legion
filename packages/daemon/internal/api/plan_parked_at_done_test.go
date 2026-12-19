package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A record of the architect's own tree parked at done takes the plan its architect gives before
// the request that runs it again, and the first step of that run runs it. Such a record is what an
// adoption leaves of each record it moves beneath a released member, and what a person's move to
// the backlog leaves of a child. Its next todo, from release_children or rerun_child, runs it again
// at a first step where a request for new work on it runs as today (record.RequestRunsToday), so
// register_plan takes the plan at generation 0, where it waits for that step. Before, the plan was
// refused PLAN_REFUSED, "started its work before Legion took plans", and the todo then started the
// first step at once on an older plan or the default steps. The control is a record at done whose
// pull request merged: its todo starts a next change, whose first step takes no earlier
// generation's plan, so the plan keeps its refusal and nothing waits at generation 0.
func TestAPlanGivenBeforeARecordParkedAtDoneRunsAgainIsItsFirstStep(t *testing.T) {
	const key = "LEGION-802"
	const doc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d83"
	// parkedAtDone records key in adoptionTree parked at done at generation 2 with status, which
	// Dispatch shows too, and doc's version 1 (planner implementer).
	parkedAtDone := func(t *testing.T, a *adoptionHarness, status string) {
		t.Helper()
		a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionTree, Project: testDispatchProject, Title: key,
			Parent: record.ParentOf(adoptionTree), Phase: phase.Done, Generation: 2, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 1})
		a.shows(key, status, adoptionTree, 2, false)
		a.statuses.documents = map[string]string{doc: key}
		a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: 1}}
		a.statuses.plans = map[string]dispatch.DocumentVersion{}
		a.statuses.givePlan(doc, 1, taskBlock("a", "planner implementer"))
	}
	// waits gives doc's version 1 for key and asserts it taken at generation 0.
	waits := func(t *testing.T, a *adoptionHarness) {
		t.Helper()
		if recorder := registerPlan(a.harness, a.architect.grant(t), key, doc, 1); recorder.Code != http.StatusOK {
			t.Fatalf("register_plan of %s parked at done = %d %s, want it taken", key, recorder.Code, recorder.Body)
		}
		if waiting := a.planAt(key, 0); waiting == nil || waiting.Version.Version != 1 {
			t.Fatalf("the plan of %s at generation 0 = %+v, want version 1 waiting there", key, waiting)
		}
	}
	// runs asserts key planning at generation 3 in adoptionTree on doc's version 1, given by the
	// tree's architect.
	runs := func(t *testing.T, a *adoptionHarness) {
		t.Helper()
		a.assertJoinedAndPlanning(key, 3)
		stored := a.planAt(key, 3)
		if stored == nil || stored.Version.ArtifactID != doc || stored.Version.Version != 1 || stored.Version.GivenBy != a.architect.token {
			t.Fatalf("the plan of %s's first step = %+v, want version 1 of %s given by %s", key, stored, doc, a.architect.token)
		}
	}

	t.Run("a record an adoption parked at done takes the plan, and its release runs it", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedAtDone(t, a, "in_progress")
		waits(t, a)
		if release := a.release(key); release.Code != http.StatusOK {
			t.Fatalf("release of %s = %d %s, want released", key, release.Code, release.Body)
		}
		runs(t, a)
	})

	t.Run("a child a person parked in the backlog takes the plan, and rerun_child runs it", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedAtDone(t, a, "backlog")
		waits(t, a)
		if rerun := a.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": a.architect.grant(t), "issue": key}, nil); rerun.Code != http.StatusOK {
			t.Fatalf("rerun_child of %s = %d %s, want it run again", key, rerun.Code, rerun.Body)
		}
		settleOwedPasses(t, a.store.Pool(), a.rankHandlers...)
		runs(t, a)
	})

	t.Run("a record at done whose pull request merged keeps its refusal", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedAtDone(t, a, "in_progress")
		if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return a.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "acme/widgets",
				Number: 78, Branch: claim.IssueBranch(key), HeadSHA: strings.Repeat("8", 40), MergeSHA: strings.Repeat("f", 40), Failing: []string{}, Generation: 2})
		}); err != nil {
			t.Fatalf("merge the pull request of %s: %v", key, err)
		}
		if recorder := registerPlan(a.harness, a.architect.grant(t), key, doc, 1); recorder.Code == http.StatusOK {
			t.Fatalf("register_plan of %s whose pull request merged = 200 %s, want a refusal", key, recorder.Body)
		}
		if waiting := a.planAt(key, 0); waiting != nil {
			t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", waiting.Version)
		}
	})
}

// A plan waiting at generation 0 for a recorded issue is the first plan of the run the issue's next
// first step starts, so it keeps the rule a run's first plan keeps: it is refused PLAN_REFUSED
// where it leaves out a task with implementation work an earlier run left, of the plan that step
// would carry without it. Here LEGION-803's task a ran its implementer step at generation 2 and
// never merged, and the record was then parked at done in the architect's own tree. A plan of task
// b alone is refused, naming task a's work, and writes nothing at generation 0. The control is a
// plan that keeps task a, which is taken there.
func TestAPlanWaitingForAFirstStepKeepsAnEarlierRunsWork(t *testing.T) {
	const key = "LEGION-803"
	const keeps, drops = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d84", "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d85"
	a := newAdoptionHarness(t, 2)
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionTree, Project: testDispatchProject, Title: key,
		Parent: record.ParentOf(adoptionTree), Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1}
	a.recordIssue(issue)
	// The plan is written before the issue is seeded at implementing, so task a is the task whose
	// implementer step ran at generation 2.
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 2, Version: 1, ArtifactID: keeps, Source: record.PlanSourceOwner,
			GivenBy: a.architect.token, GivenAt: time.Now().Add(-2 * time.Hour)}
		task := record.PlanTask{Issue: key, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 2, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent(claim.RoleImplementer)},
		}
		return a.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("seed the plan of task a at generation 2: %v", err)
	}
	issue.Phase = phase.Implementing
	a.recordIssue(issue)
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Done, "backlog", "backlog"
	a.recordIssue(issue)
	a.shows(key, "backlog", adoptionTree, 2, false)
	a.statuses.documents = map[string]string{keeps: key, drops: key}
	a.statuses.approvals = map[string]dispatch.Approval{keeps: {State: "none", LatestVersion: 2}, drops: {State: "none", LatestVersion: 1}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(keeps, 1, taskBlock("a", "implementer"))
	a.statuses.givePlan(keeps, 2, taskBlock("a", "planner implementer"))
	a.statuses.givePlan(drops, 1, taskBlock("b", "planner implementer"))

	recorder := registerPlan(a.harness, a.architect.grant(t), key, drops, 1)
	if body := recorder.Body.String(); recorder.Code != http.StatusConflict || !strings.Contains(body, `"code":"PLAN_REFUSED"`) ||
		!strings.Contains(body, "task a has implementation work") || !strings.Contains(body, "in generation 2") {
		t.Fatalf("register_plan of a plan without task a = %d %s, want 409 PLAN_REFUSED naming task a's work of generation 2", recorder.Code, body)
	}
	if waiting := a.planAt(key, 0); waiting != nil {
		t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", waiting.Version)
	}
	if recorder := registerPlan(a.harness, a.architect.grant(t), key, keeps, 2); recorder.Code != http.StatusOK {
		t.Fatalf("register_plan of a plan that keeps task a = %d %s, want it taken", recorder.Code, recorder.Body)
	}
	if waiting := a.planAt(key, 0); waiting == nil || waiting.Version.ArtifactID != keeps || waiting.Version.Version != 2 {
		t.Fatalf("the plan at generation 0 = %+v, want version 2 of the plan that keeps task a", waiting)
	}
}
