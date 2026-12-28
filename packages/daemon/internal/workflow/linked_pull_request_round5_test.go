package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheCheckAtALeaveWithNoMergeAppliedIsOfTheMergeThatLandedLast(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	eight := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	nine, ten := eight.Add(time.Hour), eight.Add(2*time.Hour)
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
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
