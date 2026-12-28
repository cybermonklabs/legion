package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestLateMergedFailureRejoinsThroughEngine(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	pr := f.pulls["c"]
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "the rejection", apply("rejection", intake.PullRequestReview{
		Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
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
	var reviewed int64
	for _, start := range startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c") {
		reviewed = max(reviewed, start.Entry)
	}
	mustTake(t, "the late review report", f.complete("c", claim.RoleReviewer, "rev-c", "", "late-review"))
	wantDefects(t, f.pool, f.issue.Key)
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitNone ||
		c.Counts.Pass != before["c"].Counts.Pass+1 || c.JoinAttempt != before["c"].JoinAttempt+1 {
		t.Fatalf("C after its late report = %+v; want it running at its step again with no step wait, at the next pass and attempt after %+v", c, before["c"])
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c"); len(starts) != 1 || starts[0].Entry <= reviewed {
		t.Fatalf("C's reviewer starts after its late report = %+v, want one start, at an entry after %d", starts, reviewed)
	}
}
