package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A. A maintainer requests changes on C's pull request while A's own pull request is open,
// so A is returned. Then A's own pull request merges, and then C's reviewer reports, late: the review
// already returned A. Main takes such a report and keeps no evidence of it, so its failure of A is no
// current failure: R7 records a defect of a current failure that names merged work
// (TestARejectedReviewOfMergedWorkStandsAndRecordsADefect), never of a late one.
//
// The controls keep A open for the late report, and merge A before the rejection so the report is
// current. A late report must not create a defect for a return already made; a current report that
// names A's failure must, and C then stands as a pass of its review leaves it: C's line ends in
// Legion's merge, so the merge's gate holds it at its review step, waiting for the read of its own
// head. The request for changes alone records no defect of work on main (spec v135, "A review round");
// the current report names A (TestARequestForChangesOfMergedWorkRecordsNoDefect is the one naming none).
func TestALateReportOfAFailureOfMergedWorkIsTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "a merged after its return", merged: true},
		{name: "control: a still open", merged: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].Counts.Pass != 1 || tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("the rejection did not return A once and hold C's wait: %+v", tasks)
			}
			if tc.merged {
				a := f.pulls["a"]
				a.State = record.PullRequestMerged
				seedPR(t, f.pool, a)
			}
			mustTake(t, "C's reviewer's late report", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
			wantDefects(t, f.pool, f.issue.Key)
		})
	}
	t.Run("control: current report of merged work", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		f.useMergedFailureHead()
		a := f.pulls["a"]
		a.State = record.PullRequestMerged
		seedPR(t, f.pool, a)
		pr := f.pulls["c"]
		mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
			State: "changes_requested", CommitID: mergedFailureHead, HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
		mustTake(t, "C's reviewer's current report naming A", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", "a"))
		wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: mergedFailureHead,
			text: "Step 1 (reviewer) of task c of LEGION-208 failed task a, whose work is already on main, so no return can take it back. " +
				"Its report (record review-report): done"})
		if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
			c.StepWait != record.StepWaitAttestation || c.Counts.Pass != 0 {
			t.Fatalf("C after its current reviewer's report = %+v, want it held at the merge's gate at its review step, as a pass holds it", c)
		}
		if _, asked := f.queuedRead("c"); !asked {
			t.Fatal("the merge's gate holds C with no read of its head asked")
		}
	})
}
