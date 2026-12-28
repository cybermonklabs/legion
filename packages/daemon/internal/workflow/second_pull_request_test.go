package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	replayIssue  = "LEGION-1276"
	replayRepo   = "acme/deploy"
	replayBranch = "legion/LEGION-1276"
	replayCIBase = "legion/LEGION-1276-ci-base"
)

var replayAt = time.Date(2026, 11, 16, 21, 0, 0, 0, time.UTC)

func replayRoot(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: replayIssue, Repo: replayRepo, DefaultBranch: "main", GitHubRepo: replayRepo, Tree: replayIssue,
		Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U", LastDispatchSeq: 1}, at)
	seedTreeLifecycle(t, pool, replayIssue)
}

func replayOpened(number int, base string, minute int) intake.PullRequestOpened {
	return intake.PullRequestOpened{Repo: replayRepo, Number: number, Branch: replayBranch, Base: base, HeadSHA: "a95b58b7",
		UpdatedAt: replayAt.Add(time.Duration(minute) * time.Minute)}
}

func replayLinks(seq int64, status string, numbers ...int) intake.DispatchIssue {
	links := []intake.PullRequestLink{}
	for _, number := range numbers {
		links = append(links, intake.PullRequestLink{Repo: replayRepo, Number: number})
	}
	return intake.DispatchIssue{Key: replayIssue, ResolvedRepo: replayRepo, Seq: seq, Type: "issue.updated", Status: status, Title: "root", Rank: "U",
		Links: links, LinksKnown: true}
}

func pullRequestSetOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var sets map[string][]record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		sets, err = record.NewStore().PullRequestSetsOf(t.Context(), tx, []string{key})
		return err
	})
	names := []string{}
	for _, pr := range sets[key] {
		names = append(names, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
	}
	return names
}

func storedPullRequest(t *testing.T, pool *pgxpool.Pool, repo string, number int) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, repo, number)
		return err
	})
	return pr
}

func mergeOf(t *testing.T, pool *pgxpool.Pool, key string) *record.PullRequest {
	t.Helper()
	var merge *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		merge, err = record.NewStore().MergePullRequest(t.Context(), tx, key)
		return err
	})
	return merge
}

func TestTheImplementersCompletionReadsTheOpenPullRequestOfItsBranch(t *testing.T) {
	t.Parallel()
	const (
		key    = "LEGION-1034"
		repo   = "acme/widgets"
		branch = "legion/LEGION-1034"
		head   = "head-4582"
	)
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedAt(t, pool, record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	seedTreeLifecycle(t, pool, key)
	implementer := wakeTokenOf(t, key, claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implementer})
	apply := applyFacts(t, pool, engine)
	at := time.Date(2026, 12, 3, 20, 0, 0, 0, time.UTC)

	mustSpend(t, "open #4582 onto main", apply("opened-4582", intake.PullRequestOpened{
		Repo: repo, Number: 4582, Branch: branch, Base: "main", HeadSHA: head, UpdatedAt: at}))
	mustSpend(t, "open #4585 onto scratch base", apply("opened-4585", intake.PullRequestOpened{
		Repo: repo, Number: 4585, Branch: branch, Base: "scratch/LEGION-1034-c-mergebase", HeadSHA: head, UpdatedAt: at.Add(time.Minute)}))
	mustSpend(t, "close #4585 unmerged", apply("closed-4585", intake.PullRequestClosed{
		Repo: repo, Number: 4585, HeadSHA: head, UpdatedAt: at.Add(2 * time.Minute)}))

	mustSpend(t, "implementer completes implementing at head-4582", complete(t, pool, engine, "implement-done", intake.HandoffComplete{
		Generation: 1, Issue: key, Role: claim.RoleImplementer, Claim: implementer,
		Summary: "implemented", Commit: head, HandoffRecord: "implement-1", HandoffVersion: 1}))

	if got := storedIssue(t, pool, key); got.Phase != phase.Testing {
		t.Fatalf("after implementer completion %s stands in %s, want %s: open #4582 on %s lets implementation move on",
			key, got.Phase, phase.Testing, branch)
	}
	if missing := noticesOf(t, pool, key, "pull-request-missing"); len(missing) != 0 {
		t.Fatalf("after implementer completion %s sent pull-request-missing %+v, want none", key, missing)
	}
	if pr := storedPullRequest(t, pool, repo, 4582); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("#4582 = %+v, want open", pr)
	}
	if pr := storedPullRequest(t, pool, repo, 4585); pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("#4585 = %+v, want closed", pr)
	}
}
