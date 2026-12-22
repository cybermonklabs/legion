package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
	// Dispatch shows too, and doc's version 1 (planner implementer reviewer: a reviewer attests the
	// implementer's work, which the workflow asks of a plan).
	parkedAtDone := func(t *testing.T, a *adoptionHarness, status string) {
		t.Helper()
		a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionTree, Project: testDispatchProject, Title: key,
			Parent: record.ParentOf(adoptionTree), Phase: phase.Done, Generation: 2, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 1})
		a.shows(key, status, adoptionTree, 2, false)
		a.statuses.documents = map[string]string{doc: key}
		a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: 1}}
		a.statuses.plans = map[string]dispatch.DocumentVersion{}
		a.statuses.givePlan(doc, 1, taskBlock(plan.DefaultTask, "planner implementer reviewer"))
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
		reportChildDesignComplete(t, a.harness, adoptionTree, key)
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
		reportChildDesignComplete(t, a.harness, adoptionTree, key)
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
