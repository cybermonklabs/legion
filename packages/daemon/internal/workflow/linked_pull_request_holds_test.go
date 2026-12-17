package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func newestOutboxID(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var newest int64
	if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&newest); err != nil {
		t.Fatalf("read the newest outbox id: %v", err)
	}
	return newest
}

func linkReadsQueuedSince(t *testing.T, pool *pgxpool.Pool, key, repo string, number int, after int64) int {
	t.Helper()
	var queued int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'pull_request_link_read' and issue = $1
		and lower(payload->>'repo') = lower($2) and (payload->>'number')::int = $3 and id > $4`, key, repo, number, after).Scan(&queued); err != nil {
		t.Fatalf("count the queued reads of %s#%d: %v", repo, number, err)
	}
	return queued
}

func noHoldTold(t *testing.T, pool *pgxpool.Pool, key, after, why string) {
	t.Helper()
	if holds := noticesOf(t, pool, key, "pr-holds-close"); len(holds) > 0 {
		t.Errorf("%s told the architect %+v, want no pull request holding the close: %s", after, holds, why)
	}
}

// A link whose pull request merged in an earlier run of the issue holds nothing of the next run's
// close (dispatch://INFRA-5910 D4; plan decision 23).
func TestALinkWhosePullRequestMergedInAnEarlierRunHoldsNoCloseOfTheNext(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := noCheckEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
	mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
	stillOpen(t, pool, root.Key, phase.Merging, "the merge of "+linkedPR+" with #42 open")

	cleared := storedIssue(t, pool, root.Key)
	before := newestOutboxID(t, pool)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.ClearGeneration(t.Context(), tx, cleared, time.Now().UTC())
	})
	next := cleared
	next.Generation++
	seedAt(t, pool, next, phase.Merging)
	if linkReadsQueuedSince(t, pool, root.Key, deployLink.Repo, deployLink.Number, before) > 0 {
		mustSpend(t, "the new run's read of "+linkedPR, apply("reread-6990", linkRead(root.Key, deployLink.Repo, deployLink.Number,
			record.PullRequestMerged, "fix/deploy")))
	}

	mustSpend(t, "the new run's merge of #42", apply("merged-42", ownMergedFact()))
	noHoldTold(t, pool, root.Key, "the new run's merge of #42", linkedPR+" merged in the earlier run")
	closedDone(t, pool, root.Key, "the new run's merge of #42, with "+linkedPR+" merged in the earlier run")
}

// A link that names a pull request of the issue under the other name of a configured rename is the
// same pull request, and holds the close only while that pull request is open.
func TestALinkUnderTheOtherNameOfARenameHoldsNoCloseOnceItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := renamedEngine(renamedLegion)
	engine.cfg.ProductionCheckRole = ""
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of cybermonklabs/legion#42", apply("linked-42", linkEvent(t, pool, root.Key, "", 2,
		intake.PullRequestLink{Repo: "cybermonklabs/legion", Number: 42})))

	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "cybermonklabs/legion", Number: 42, MergeSHA: "merge-42"}))
	noHoldTold(t, pool, root.Key, "the merge of #42", "the link names #42, which merged")
	closedDone(t, pool, root.Key, "the merge of #42, linked under the repository's new name")
}

// A merge of a linked pull request that GitHub delivers after the daemon's read of it asked GitHub,
// and before that read's answer lands, is not lost.
func TestAMergeOfALinkedPullRequestBeforeItsFirstReadLandsIsNotLost(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := noCheckEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
	before := newestOutboxID(t, pool)
	apply("merged-6990", deployMerged)
	mustSpend(t, "the read's answer, asked before the merge", apply("read-open", linkRead(root.Key, deployLink.Repo, deployLink.Number,
		record.PullRequestOpen, "fix/deploy")))
	if linkReadsQueuedSince(t, pool, root.Key, deployLink.Repo, deployLink.Number, before) > 0 {
		mustSpend(t, "the read the merge asked for", apply("reread-6990", linkRead(root.Key, deployLink.Repo, deployLink.Number,
			record.PullRequestMerged, "fix/deploy")))
	}

	mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
	noHoldTold(t, pool, root.Key, "the merge of #42", linkedPR+" merged")
	closedDone(t, pool, root.Key, "the merge of #42, with "+linkedPR+" merged before its read landed")
}

// A pull request on another issue's branch stays that issue's when a link of this issue is read
// before the other issue's own open of it lands.
func TestALinkReadBeforeAnotherIssuesOpenLeavesItsPullRequestToThatIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedTestingRoot(t, pool)
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-209",
		Project: "LEGION", Title: "another root", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-209")
	apply := applyFacts(t, pool, stepEngine(nil))
	theirs := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 50}
	mustSpend(t, "the link of LEGION-209's #50", apply("linked-50", linksOf(root.Key, 2, "in_progress", theirs)))
	mustSpend(t, "the read of #50", apply("read-50", linkRead(root.Key, "sjawhar/legion", 50, record.PullRequestOpen, "legion/LEGION-209")))
	mustSpend(t, "the open of #50 on legion/LEGION-209", apply("opened-50", intake.PullRequestOpened{
		Repo: "sjawhar/legion", Number: 50, Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-50", UpdatedAt: linkedAt.Add(time.Minute)}))

	if pr := storedPullRequest(t, pool, "sjawhar/legion", 50); pr == nil || pr.Issue != "LEGION-209" {
		t.Errorf("#50 is %+v, want it LEGION-209's: it stands on LEGION-209's branch", pr)
	}
	if links := storedLinks(t, pool, root.Key); len(links) != 1 || links[0].Refused != record.LinkRefusedOtherIssue {
		t.Errorf("the links of %s are %+v, want #50 refused as another issue's", root.Key, links)
	}
}

func TestLinkedReadKeepsDefaultBranchUnderTheLinkRepository(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, noCheckEngine())
	link := intake.PullRequestLink{Repo: "old/repo", Number: 90}
	mustSpend(t, "link", apply("link-old", linkEvent(t, pool, root.Key, "", 2, link)))
	read := linkRead(root.Key, link.Repo, link.Number, record.PullRequestOpen, "work")
	read.BaseRepo, read.HeadRepo, read.DefaultBranch = "new/repo", "new/repo", "trunk"
	mustSpend(t, "link read", apply("read-old", read))
	var branch string
	if err := pool.QueryRow(t.Context(), `select default_branch from repository_default_branches where repo = 'old/repo'`).Scan(&branch); err != nil {
		t.Fatal(err)
	}
	if branch != "trunk" {
		t.Fatalf("default branch = %q, want trunk", branch)
	}
}
