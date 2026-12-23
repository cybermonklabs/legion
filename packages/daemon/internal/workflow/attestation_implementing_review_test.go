package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestImplementingReviewKeepsOrdinaryReturn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		listed          []string
		failed          []string
		completionFirst bool
	}{
		{name: "request before report", listed: []string{"a"}, failed: []string{"a"}},
		{name: "report before request", listed: []string{"a"}, failed: []string{"a"}, completionFirst: true},
		{name: "report names both before request", listed: []string{"a"}, failed: []string{"c", "a"}, completionFirst: true},
		{name: "own work alone needs no list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, needs: []string{"a"}, attests: tc.listed, state: record.TaskRunning, place: stepPlace(2)})
			pr := f.pulls["c"]
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			complete := func() {
				mustTake(t, "the review naming its failed tasks", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", tc.failed...))
			}
			unchanged := func() {
				t.Helper()
				tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
				if a, c := tasks["a"], tasks["c"]; a.State != record.TaskPassed || a.Counts.Pass != 0 ||
					c.Place != stepPlace(2) || c.State != record.TaskRunning || c.StepWait != record.StepWaitNone || c.Counts.Pass != 0 {
					t.Fatalf("before the failed work was known: A = %s at pass %d, C = %s at %v, wait %q, pass %d; no task should have returned",
						a.State, a.Counts.Pass, c.State, c.Place, c.StepWait, c.Counts.Pass)
				}
			}
			if tc.completionFirst {
				complete()
				unchanged()
			}
			event := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: pr.HeadSHA,
				HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "The tested changes do not work."}
			mustTake(t, "the request for changes", applyFactsRaw(t, f.pool, f.engine)("rejection", event))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			a, c := tasks["a"], tasks["c"]
			if a.State != record.TaskPassed || a.Counts.Pass != 0 || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")) != 0 {
				t.Errorf("A = %s at pass %d; want no return based on C's review", a.State, a.Counts.Pass)
			}
			if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone || c.Counts.Pass != 1 ||
				len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "c")) != 1 {
				t.Errorf("C = %s at %v, wait %q, pass %d; want it returned to implementation once", c.State, c.Place, c.StepWait, c.Counts.Pass)
			}
		})
	}
}
