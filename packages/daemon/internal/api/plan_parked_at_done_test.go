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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAPlanGivenBeforeAChildsTodoRunsItsFirstStep(t *testing.T) {
	const key = "LEGION-802"
	const doc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d83"
	parkedAtDone := func(a *adoptionHarness, status string) {
		a.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionTree, Project: testDispatchProject, Title: key,
			Parent: record.ParentOf(adoptionTree), Phase: phase.Done, Generation: 2, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 1})
		a.shows(key, status, adoptionTree, 2, false)
	}
	showPlans := func(a *adoptionHarness, latest int) {
		a.statuses.documents = map[string]string{doc: key}
		a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: latest}}
		a.statuses.plans = map[string]dispatch.DocumentVersion{}
		if latest == 2 {
			a.statuses.givePlan(doc, 1, taskBlock("a", "implementer reviewer"))
		}
		a.statuses.givePlan(doc, latest, taskBlock("a", "planner implementer"))
	}

	// An unrecorded child is started by its managing architect's own todo, which Dispatch marks
	// authorized while the child is unstarted and unpaused. A child parked at done has started, so
	// only a person or the controller sets it to todo again: a person's todo starts those.
	for _, tc := range []struct {
		name, status string
		parked       bool
		version      int
		todoSeq      int64
		generation   uint64
	}{
		{name: "unrecorded", status: "triage", version: 2, todoSeq: 2, generation: 1},
		{name: "in_progress", status: "in_progress", parked: true, version: 1, todoSeq: 3, generation: 3},
		{name: "backlog", status: "backlog", parked: true, version: 1, todoSeq: 3, generation: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdoptionHarness(t, 2)
			if tc.parked {
				parkedAtDone(a, tc.status)
			} else {
				a.shows(key, tc.status, adoptionTree, 1, false)
			}
			showPlans(a, tc.version)
			grant := a.architect.grant(t)
			if recorder := registerPlan(a.harness, grant, key, doc, tc.version); recorder.Code != http.StatusOK {
				t.Fatalf("register_plan of %s = %d %s, want it taken", key, recorder.Code, recorder.Body)
			}
			if tc.version == 2 {
				refused(t, registerPlan(a.harness, grant, key, doc, 1), http.StatusConflict, "PLAN_VERSION_OLD")
			}
			if waiting := a.planAt(key, 0); waiting == nil || waiting.Version.Version != tc.version {
				t.Fatalf("the plan of %s at generation 0 = %+v, want version %d waiting there", key, waiting, tc.version)
			}
			if tc.parked {
				a.observeTodo(key, tc.todoSeq)
			} else {
				a.observeArchitectTodo(key, tc.todoSeq)
			}
			a.assertJoinedAndPlanning(key, tc.generation)
			stored := a.planAt(key, tc.generation)
			if stored == nil || stored.Version.ArtifactID != doc || stored.Version.Version != tc.version || stored.Version.GivenBy != a.architect.token {
				t.Fatalf("the plan of %s's first step = %+v, want version %d of %s given by %s", key, stored, tc.version, doc, a.architect.token)
			}
		})
	}

	t.Run("a record at done whose pull request merged keeps its refusal", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedAtDone(a, "in_progress")
		showPlans(a, 1)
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
