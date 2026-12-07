package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A leave at no merge (here the departure of the issue beneath, which judges the root's close again
// with no merge applied) takes as the merge snapshot the merge of the set that landed last
// (dispatch://INFRA-5910 D6: the newest merge of the set), and the read of the checks opens a check
// of each merge of the run. LEGION-208, in merging, waits for LEGION-209 beneath it. It links
// acme/deploy#6990, which merged at 09:00 before its link was read: the first read records it
// merged, with GitHub's updated_at of 09:00 and no merge time, since the read carries none. Its own
// #42, last pushed at 08:00, merges at 10:00. Then LEGION-209 leaves, and LEGION-208 closes: its
// snapshot is #42's merge, the one that landed last, whichever order the newest is read by, GitHub's
// merge times or the order the daemon applied the merges, and a check of #42's merge and one of
// #6990's stand.
//
// The fault it catches: a choice of the newest merge that compares merge times only where both
// pull requests carry one and otherwise the moment GitHub last changed each (mergedAfter,
// record.PullRequest.ChangedAfter), under which #42's 08:00 push is weighed against #6990's 09:00
// update rather than #42's 10:00 merge, and the snapshot is #6990, the older merge.
func TestTheCheckAtALeaveWithNoMergeAppliedIsOfTheMergeThatLandedLast(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	eight := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	nine, ten := eight.Add(time.Hour), eight.Add(2*time.Hour)
	root := stepRoot(t, pool, phase.Merging)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: "head", HeadUpdatedAt: eight, Failing: []string{}})
	child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
	apply := applyFacts(t, pool, engine)

	mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestMerged, "fix/deploy")
	read.UpdatedAt = nine
	mustSpend(t, "the first read of "+linkedPR+", merged at 09:00", apply("read-6990", read))
	if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.Linked {
		t.Fatalf("premise: after its first read %s is %+v, want it merged and linked", linkedPR, pr)
	}
	mustSpend(t, "the merge of #42 at 10:00", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42",
		HeadSHA: "head", MergedAt: ten}))
	stillOpen(t, pool, root.Key, phase.Verifying, "the merge of #42 with "+child.Key+" beneath it")
	if check := productionCheck(t, pool, root.Key); check != nil {
		t.Fatalf("premise: while %s waits in merging its check = %+v, want none", root.Key, check)
	}

	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, child.Key+" leaves", apply("child-done", intake.DispatchIssue{Key: child.Key, Parent: root.Key, ResolvedRepo: "sjawhar/legion",
		Seq: 2, Type: "issue.closed", Status: "done", Title: child.Title, Rank: "V"}))
	closedDone(t, pool, root.Key, child.Key+"'s leave")
	readTheChecks(t, pool, apply, root.Key)
	if got := storedIssue(t, pool, root.Key).Merge; got.Repo != "sjawhar/legion" || got.Number != 42 || got.SHA != "merge-42" {
		t.Fatalf("after the close of %s at %s's leave its merge snapshot = %+v, want #42's merge at 10:00, which landed after %s's at 09:00",
			root.Key, child.Key, got, linkedPR)
	}
	checkOfEachMerge(t, pool, root.Key, "the close of "+root.Key+" at "+child.Key+"'s leave",
		record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-42"}, record.Merge{Repo: deployLink.Repo, Number: deployLink.Number, SHA: "merge-6990"})
}
