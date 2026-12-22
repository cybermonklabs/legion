package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestJoinWaitMoveGitHubReviewsDoNotReplaceAJoinOrDecideItsReview(t *testing.T) {
	t.Parallel()
	r := rejoinedAtItsReviewer(t, "head-a", "head-c")
	f, key := r.f, r.f.issue.Key
	for _, tc := range []struct {
		id       string
		state    string
		reviewID int64
	}{
		{id: "second-rejection", state: "changes_requested", reviewID: 2},
		{id: "approval", state: "approved", reviewID: 3},
	} {
		r.apply(tc.id, r.review(tc.reviewID, "head-c", tc.state, "GitHub review"))
		tasks := tasksOf(t, f.pool, f.engine, key)
		if a, c := tasks["a"], tasks["c"]; a.State != record.TaskPassed || a.Counts.Pass != 1 ||
			c.Place != stepPlace(1) || !joinRowActs(c, r.before.JoinAttempt) || tasks["z"].State != record.TaskWaiting {
			t.Fatalf("%s while C waits for its join moved work: A = %+v, C = %+v, Z = %+v", tc.state, a, c, tasks["z"])
		}
		if row := reviewerRowOf(t, f.pool, key, "c"); row.Decision != nil {
			t.Fatalf("%s while C waits for its join wrote a decision: %+v", tc.state, row.Decision)
		}
		if len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")) != 0 {
			t.Fatalf("%s while C waits for its join started its reviewer", tc.state)
		}
	}

	joinEnds(t, f.pool, f.engine, key, "c")
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone {
		t.Fatalf("C after its join = %+v, want a running review", c)
	}
	done := reviewCompletion(t, f.pool, key, "head-c", "pass")
	done.HandoffRecord = "c-review-after-join"
	mustTake(t, "the reviewer's completion after its join", r.apply("c-review-after-join", done))
	if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskPassed || c.PassedHead != "head-c" {
		t.Fatalf("C after its review completion = %+v, want it passed at head-c", c)
	}
}
