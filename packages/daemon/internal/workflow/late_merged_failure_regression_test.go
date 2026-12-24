package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A. A maintainer's rejection returns A, which holds C's failure of A until A passes again.
// A's implementer passes, a person merges A's own pull request into main, and then C's reviewer
// reports, late. The failure was answered by A's return before A reached main, so no defect of it is
// recorded, and C rejoins once to read A's new head.
//
// The fault it catches is that held failure read as a failure of work on main once A merges, which
// releases C past its review with no rejoin, or records a defect of a failure the return answered.
func TestLateMergedFailureRejoinsThroughEngine(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	pr := f.pulls["c"]
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "the rejection", apply("rejection", intake.PullRequestReview{
		Repo: pr.Repo, Number: pr.Number, ID: 1, State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
		Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if before["a"].Counts.Pass != 1 || before["c"].StepWait != record.StepWaitAttestation {
		t.Fatalf("the rejection did not return A and hold C: %+v", before)
	}
	mustTake(t, "A's implementation after its return", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-fixed"))
	pullA := f.pulls["a"]
	mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
		Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskPassed {
		t.Fatalf("A after its implementation and its merge = %+v, want it passed", a)
	}
	mustTake(t, "the late review report", f.complete("c", claim.RoleReviewer, "rev-c", "", "late-review"))
	wantDefects(t, f.pool, f.issue.Key)
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.StepWait != record.StepWaitJoin || c.Counts.Pass != before["c"].Counts.Pass+1 || c.JoinAttempt != before["c"].JoinAttempt+1 {
		t.Fatalf("C after its late report = %+v; want one rejoin, at the next pass and attempt after %+v", c, before["c"])
	}
}
