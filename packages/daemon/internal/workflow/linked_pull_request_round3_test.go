package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheFirstLookOfACheckOpenedWhileALinkHoldsTheCloseRunsOnceTheIssueCloses(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head"}))
	stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 with "+linkedPR+" open")

	before := lookStarts(t, pool, root.Key)
	if check := productionCheck(t, pool, root.Key); check != nil || len(before) > 0 {
		t.Fatalf("premise: while %s waits in merging its check = %+v and %d look start(s) are queued, want none while it runs", root.Key, check, len(before))
	}

	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the removal of the link", apply("unlinked", linkEvent(t, pool, root.Key, "", 3)))
	closedDone(t, pool, root.Key, "the removal of the link")
	readTheChecks(t, pool, apply, root.Key)
	done := storedIssue(t, pool, root.Key)
	check := productionCheck(t, pool, root.Key)
	if check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-a" {
		t.Fatalf("after the close the check of %s = %+v, want open for #42 at merge-a", root.Key, check)
	}
	runs := 0
	for _, start := range lookStarts(t, pool, root.Key)[len(before):] {
		if record.LookHolds(&done, check, start.Role, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) {
			runs++
		}
	}
	if runs == 0 {
		t.Fatalf("after the close of %s no start of its check's look is queued that the outbox would run: the %d start(s) queued while the link held the close finish without acting, and the close queued none",
			root.Key, len(before))
	}
}

func TestALinkedMergeOntoAnotherIssuesBranchJudgesTheClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := noCheckEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	seedIssue(t, pool, record.Issue{Key: "LEGION-300", Repo: "acme/deploy", DefaultBranch: "main", GitHubRepo: "acme/deploy", Tree: "LEGION-300",
		Project: "LEGION", Title: "another root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-300", Repo: "acme/deploy", Number: 300,
		Branch: "legion/LEGION-300", Base: "main", HeadSHA: "head-300", Failing: []string{}})
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of "+linkedPR, apply("linked-6990", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	read := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
	read.Base = "legion/LEGION-300"
	mustSpend(t, "the read of "+linkedPR, apply("read-6990", read))
	if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen || pr.Issue != root.Key {
		t.Fatalf("premise: %s is %+v, want it open and linked by %s", linkedPR, pr, root.Key)
	}
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head"}))
	stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 with "+linkedPR+" open")

	mustSpend(t, "the merge of "+linkedPR+" onto LEGION-300's branch", apply("merged-6990", intake.PullRequestMerged{Repo: deployLink.Repo,
		Number: deployLink.Number, MergeSHA: "merge-6990", HeadSHA: "head-6990", Base: "legion/LEGION-300"}))
	closedDone(t, pool, root.Key, "the merge of "+linkedPR+" onto LEGION-300's branch")
}
