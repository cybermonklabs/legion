package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The production check of the merge whose close a linked pull request held starts its first look
// once the issue closes (dispatch://INFRA-5910 D6: each merge has its own production check).
// LEGION-208, in merging, links acme/deploy#6990, open. Its own #42 merges: the link holds the
// close, so the issue stays in merging, and the check of #42's merge opens. The outbox runs a look
// start only for an issue out of the workflow (record.WhyLookDoesNotHold: the issue in the
// workflow), so a start queued while the issue waits in merging finishes without acting when the
// outbox runs it, at once. The link is then removed, and the issue closes at that judge. The check
// of #42 stands open, and a start of its look that the outbox would run must be queued by then.
//
// The fault it catches: a check opened at a merge whose close a link holds, whose one look start
// is queued while the issue is still in the workflow, and a close whose openCheck finds the check
// of that same merge and starts nothing (check.go, "not opened again"), under which the check's
// first look runs only after its look's bound and its retry, hours after the close.
func TestTheFirstLookOfACheckOpenedWhileALinkHoldsTheCloseRunsOnceTheIssueCloses(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Merging)
	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head"}))
	stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42 with "+linkedPR+" open")

	held := storedIssue(t, pool, root.Key)
	before := lookStarts(t, pool, root.Key)
	if check := productionCheck(t, pool, root.Key); check != nil {
		for _, start := range before {
			if why := record.WhyLookDoesNotHold(&held, check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID); why == "" {
				t.Fatalf("premise: a look start queued while %s waits in merging holds for the outbox, want it refused as the issue in the workflow", root.Key)
			}
		}
	}

	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the removal of the link", apply("unlinked", linkEvent(t, pool, root.Key, "", 3)))
	closedDone(t, pool, root.Key, "the removal of the link")
	done := storedIssue(t, pool, root.Key)
	check := productionCheck(t, pool, root.Key)
	if check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-a" {
		t.Fatalf("after the close the check of %s = %+v, want open for #42 at merge-a", root.Key, check)
	}
	runs := 0
	for _, start := range lookStarts(t, pool, root.Key)[len(before):] {
		if record.WhyLookDoesNotHold(&done, check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) == "" {
			runs++
		}
	}
	if runs == 0 {
		t.Fatalf("after the close of %s no start of its check's look is queued that the outbox would run: the %d start(s) queued while the link held the close finish without acting, and the close queued none",
			root.Key, len(before))
	}
}

// The merge of a linked pull request onto another issue's branch judges the close of the issue
// that links it, as any merge of a linked pull request does (dispatch://INFRA-5910 D4: the merge
// of a pull request is recorded, and the close happens once no pull request of the set holds it).
// LEGION-208, in merging, links acme/deploy#6990, open onto legion/LEGION-300, the branch of
// LEGION-300's open #300 there. Its own #42 merges: the link holds the close. Then #6990 merges
// onto LEGION-300's branch: nothing of LEGION-208's set holds its close any longer, and it closes.
//
// The fault it catches: a merge handler that, for a merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase), tells the architect and returns before it judges the
// close, under which LEGION-208 waits in merging until the next boot's sweep or the next change of
// its links.
func TestALinkedMergeOntoAnotherIssuesBranchJudgesTheClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := noCheckEngine()
	root := stepRoot(t, pool, phase.Merging)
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
