package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The task's own pull request, which its issue also links in Dispatch, merged onto the branch of
// the open pull request of an issue not above it is a stacked merge, as it is without the link: it
// closes nothing, and the architect is told how a child ends (record.EndChildRule), as
// TestAMergeIntoAStackedBaseClosesNothing tells it for the same merge with no link. The rule of a
// linked pull request (dispatch://INFRA-5910 D4) is for a linked pull request that is not the
// task's own: the merge of the task's own pull request is the task's merge, linked or not, as
// TestAnIssueWithTwoPullRequestsClosesAtTheLastMerge's "a merge of the task's own pull request the
// issue links" closes the issue at it.
//
// The fault it catches: a merge handler that takes every linked pull request merged into another
// issue's branch for a linked pull request that is not the task's own (merged reads pr.Linked
// alone), under which the architect is told that the close "is judged again" and the prompt tells
// it to end nothing by hand, the judge closes nothing (closeAwaitingMerge returns on
// MergedIntoIssueBase), and the child waits in merging with nobody told to end it.
func TestTheOwnPullRequestLinkedAndMergedOntoAnotherIssuesBranchIsAStackedMerge(t *testing.T) {
	t.Parallel()
	const root, child, owner = "ACME-0", "ACME-1", "ACME-5"
	const repo, base = "acme/widgets", "legion/ACME-5"
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}, nil, testCore)
	apply := func(source, id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), source, id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
		}
	}
	seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: owner, Tree: owner, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "owner", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{Issue: owner, Repo: repo, Number: 42, Branch: base, Base: "main", HeadSHA: "head-42",
		State: record.PullRequestOpen})
	issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
	seedAt(t, pool, issue, issue.Phase)
	seedStackedArchitects(t, pool, root, child)
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head",
		State: record.PullRequestOpen})
	apply("dispatch", "linked-43", intake.DispatchIssue{Key: child, Parent: root, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
		Status: issue.Status, Title: issue.Title, Rank: issue.Rank, Links: []intake.PullRequestLink{{Repo: repo, Number: 43}}, LinksKnown: true})
	if pr := storedPullRequest(t, pool, repo, 43); pr == nil || !pr.Linked || pr.Issue != child {
		t.Fatalf("premise: %s#43 is %+v, want %s's own pull request, linked", repo, pr, child)
	}

	apply("github", "merged-43", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base,
		MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)})
	if got := storedIssue(t, pool, child); got.Phase != phase.Merging || got.Status != "retro" {
		t.Fatalf("after the merge of %s's own #43 onto %s it stands in %s at %s, want merging at retro: a stacked merge closes nothing", child, base, got.Phase, got.Status)
	}
	notice := assertStackedMergeNotice(t, pool, issue)
	for _, want := range []string{"#43", base, record.EndChildRule} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("after the merge of %s's own linked #43 onto %s the architect's notice = %q, want it to contain %q, as for the same merge with no link: nothing else ends the child",
				child, base, notice.Reason, want)
		}
	}
	if strings.Contains(notice.Reason, "judged again") {
		t.Fatalf("after the merge of %s's own linked #43 onto %s the architect's notice = %q, want no word of a linked pull request that is not the task's own",
			child, base, notice.Reason)
	}
}

// The production check of a linked pull request's merge that lands while its issue still runs
// opens when the issue leaves the workflow, whatever ends it, and its first look starts then: no
// merge opens a check while the issue is in the workflow, and the leave opens the check of each
// merge of the issue's run (mergesOfRun). LEGION-209, in reviewing, links acme/deploy#6990, open;
// #6990 merges into main, and no check opens. Its own #43 is then closed without a merge, and a
// person ends LEGION-209 with done. The check of #6990's merge stands open, and a start of its
// first look that the outbox runs is queued by then.
//
// The fault it catches: a leave that opens the check of the issue's own merge alone (leave's
// merged, openChecksIfMerged), under which #6990's merge, the one merge of the set, is never checked.
func TestTheCheckOfALinkedMergeStartsItsFirstLookWhenTheIssueEndsWithoutItsOwnMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Implementing)
	child := stepChild(t, pool, "LEGION-209", phase.Reviewing, nil)
	seedChildPR(t, pool, record.PullRequestOpen)
	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, child.Key, root.Key, 2, "fix/deploy")

	mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
	stillOpen(t, pool, child.Key, phase.Reviewing, "the merge of "+linkedPR)
	if check := productionCheck(t, pool, child.Key); check != nil {
		t.Fatalf("premise: after the merge of %s the check of %s = %+v, want none while %s runs", linkedPR, child.Key, check, child.Key)
	}

	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the close of #43 without a merge", apply("closed-43", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 43, HeadSHA: "head-43",
		UpdatedAt: clock.now}))
	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "a person's done", apply("child-done", intake.DispatchIssue{Key: child.Key, Parent: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 3,
		Type: "issue.closed", Status: record.DoneStatus, Title: child.Key, Rank: child.Rank}))
	done := storedIssue(t, pool, child.Key)
	if InWorkflow(done) {
		t.Fatalf("premise: after a person's done %s stands in %s at %s, want it out of the workflow", child.Key, done.Phase, done.Status)
	}
	check := productionCheck(t, pool, child.Key)
	if check == nil || !check.Open() || check.Number != deployLink.Number || check.MergeSHA != deployMerged.MergeSHA {
		t.Fatalf("after %s left the workflow the check of %s = %+v, want open for #%d at %s", child.Key, child.Key, check, deployLink.Number, deployMerged.MergeSHA)
	}
	var runs []string
	for _, start := range lookStarts(t, pool, child.Key) {
		if record.WhyLookDoesNotHold(&done, check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) == "" {
			runs = append(runs, fmt.Sprintf("look %d", start.CheckLook))
		}
	}
	if len(runs) == 0 {
		t.Fatalf("after %s left the workflow no start of the first look of its check of %s's merge is queued that the outbox would run (check %+v): its first look waits for the check's bound at %s",
			child.Key, linkedPR, check, check.BoundAt.Format(time.RFC3339))
	}
}
