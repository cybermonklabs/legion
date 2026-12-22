package workflow

import (
	"bytes"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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

// The replay of an incident, in a neutral repository: replayIssue is a root of acme/deploy on the
// default plan, the plan of one task the step runs' upgrade gives a run with no plan rows (seedAt).
// GitHub held acme/deploy#3654 from replayBranch onto main, then the draft acme/deploy#3955 from that
// branch onto a scratch base.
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

// pullRequestSetOf is each pull request of key's set as the record reads it
// (record.Store.PullRequestSetsOf), as owner/name#number, in its order.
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

// storedPullRequest is pull request number of repo as the record reads it by its repository and
// number, nil where it holds no row of it.
func storedPullRequest(t *testing.T, pool *pgxpool.Pool, repo string, number int) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, repo, number)
		return err
	})
	return pr
}

// mergeOf is the pull request of key's merge (record.Store.MergePullRequest).
func mergeOf(t *testing.T, pool *pgxpool.Pool, key string) *record.PullRequest {
	t.Helper()
	var merge *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		merge, err = record.NewStore().MergePullRequest(t.Context(), tx, key, "")
		return err
	})
	return merge
}

// A second pull request from an issue's branch replaces none (dispatch://INFRA-5910 D1), replaying
// INFRA-1276 on 2026-11-16 in a neutral repository.
func TestASecondPullRequestFromTheBranchReplacesNone(t *testing.T) {
	t.Parallel()
	draft := fmt.Sprintf("%s#%d", replayRepo, 3955)
	openedLogging := func(t *testing.T, at phase.Phase, log *slog.Logger) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
		t.Helper()
		pool := migratedPool(t)
		replayRoot(t, pool, at)
		engine := testEngine(config.DesignGateRootIssues, log)
		engine.cfg.ProductionCheckRole = ""
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the open of #3654", apply("opened-3654", replayOpened(3654, "main", 0)))
		mustSpend(t, "the open of #3955", apply("opened-3955", replayOpened(3955, replayCIBase, 5)))
		return pool, apply
	}
	opened := func(t *testing.T, at phase.Phase) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
		t.Helper()
		return openedLogging(t, at, nil)
	}

	t.Run("both stand, and #3654 stays the issue's pull request", func(t *testing.T) {
		pool, _ := opened(t, phase.Reviewing)
		for _, want := range []struct {
			number int
			base   string
		}{{3654, "main"}, {3955, replayCIBase}} {
			pr := storedPullRequest(t, pool, replayRepo, want.number)
			if pr == nil || pr.State != record.PullRequestOpen || pr.Base != want.base || pr.Issue != replayIssue {
				t.Errorf("#%d is %+v, want open onto %s for %s: a second pull request from %s replaces none", want.number, pr, want.base, replayIssue, replayBranch)
			}
		}
		if merge := mergeOf(t, pool, replayIssue); merge == nil || merge.Number != 3654 {
			t.Errorf("the issue's pull request is %+v, want #3654, the first opened onto the task's base", merge)
		}
		if got, want := pullRequestSetOf(t, pool, replayIssue), []string{replayRepo + "#3654", draft}; !slices.Equal(got, want) {
			t.Errorf("the set of %s is %v, want %v", replayIssue, got, want)
		}
	})

	t.Run("the open of #3955 logs one line that names #3654 and #3955", func(t *testing.T) {
		var logged bytes.Buffer
		openedLogging(t, phase.Reviewing, slog.New(slog.NewTextHandler(&logged, nil)))
		var both []string
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			if strings.Contains(line, replayRepo+"#3654") && strings.Contains(line, draft) {
				both = append(both, line)
			}
		}
		if len(both) != 1 {
			t.Errorf("the opens of #3654 and #3955 logged %d lines that name both: %q; want one, at the open of #3955 on the branch where #3654 is open",
				len(both), both)
		}
	})

	t.Run("the close of #3955 tells the architect #3654 is still open", func(t *testing.T) {
		pool, apply := opened(t, phase.Reviewing)
		mustSpend(t, "the close of #3955", apply("closed-3955", intake.PullRequestClosed{Repo: replayRepo, Number: 3955, HeadSHA: "a95b58b7",
			UpdatedAt: replayAt.Add(10 * time.Minute)}))
		if got := noticesOf(t, pool, replayIssue, "pr-closed-unmerged"); len(got) != 0 {
			t.Errorf("the close of #3955 sent pr-closed-unmerged %+v, want none: #3654, the issue's pull request, is open", got)
		}
		others := noticesOf(t, pool, replayIssue, "pr-closed-others-open")
		if len(others) != 1 || !strings.Contains(others[0].Reason, replayRepo+"#3654") {
			t.Errorf("the close of #3955 sent pr-closed-others-open %+v, want one that names %s#3654 as still open", others, replayRepo)
		}
		if got := storedIssue(t, pool, replayIssue); got.Phase != phase.Reviewing {
			t.Errorf("after the close of #3955 %s stands in %s, want reviewing: the close moves nothing", replayIssue, got.Phase)
		}
	})

	t.Run("a link of #3955 takes it into the set as linked", func(t *testing.T) {
		pool, apply := opened(t, phase.Reviewing)
		mustSpend(t, "the link of #3955", apply("linked-3955", replayLinks(2, PhaseStatus(phase.Reviewing), 3955)))
		if pr := storedPullRequest(t, pool, replayRepo, 3955); pr == nil || !pr.Linked {
			t.Errorf("#3955 is %+v, want it linked", pr)
		}
		if merge := mergeOf(t, pool, replayIssue); merge == nil || merge.Number != 3654 {
			t.Errorf("the issue's pull request is %+v, want #3654: a link makes no pull request the task's own", merge)
		}
		if got, want := pullRequestSetOf(t, pool, replayIssue), []string{replayRepo + "#3654", draft}; !slices.Equal(got, want) {
			t.Errorf("the set of %s is %v, want %v", replayIssue, got, want)
		}
	})

	t.Run("at #3654's merge the linked #3955 holds the close", func(t *testing.T) {
		pool, apply := opened(t, phase.Merging)
		mustSpend(t, "the link of #3955", apply("linked-3955", replayLinks(2, PhaseStatus(phase.Merging), 3955)))
		mustSpend(t, "the merge of #3654", apply("merged-3654", intake.PullRequestMerged{Repo: replayRepo, Number: 3654, MergeSHA: "merge-3654",
			HeadSHA: "a95b58b7"}))
		if got := storedIssue(t, pool, replayIssue); got.Phase != phase.Merging || got.Status == "done" {
			t.Errorf("after #3654's merge %s stands in %s at %s, want merging: the linked #3955 is open, and holds the close", replayIssue, got.Phase, got.Status)
		}
		holds := noticesOf(t, pool, replayIssue, "pr-holds-close")
		if len(holds) != 1 || !strings.Contains(holds[0].Reason, draft) || !strings.Contains(holds[0].Reason, "link") {
			t.Errorf("the hold sent pr-holds-close %+v, want one that names %s and the removal of its link", holds, draft)
		}
	})

	t.Run("with its link removed #3955 stays in the set and the issue closes", func(t *testing.T) {
		pool, apply := opened(t, phase.Merging)
		mustSpend(t, "the link of #3955", apply("linked-3955", replayLinks(2, PhaseStatus(phase.Merging), 3955)))
		if pr := storedPullRequest(t, pool, replayRepo, 3955); pr == nil || !pr.Linked {
			t.Fatalf("after its link #3955 is %+v, want it linked", pr)
		}
		mustSpend(t, "the merge of #3654", apply("merged-3654", intake.PullRequestMerged{Repo: replayRepo, Number: 3654, MergeSHA: "merge-3654",
			HeadSHA: "a95b58b7"}))
		mustSpend(t, "the removal of #3955's link", apply("unlinked-3955", replayLinks(3, storedIssue(t, pool, replayIssue).Status)))
		if merge := mergeOf(t, pool, replayIssue); merge == nil || merge.Number != 3654 {
			t.Errorf("the merge of %s is %+v, want #3654: a merged pull request stays the task's own", replayIssue, merge)
		}
		if pr := storedPullRequest(t, pool, replayRepo, 3955); pr == nil || pr.Linked || !slices.Contains(pullRequestSetOf(t, pool, replayIssue), draft) {
			t.Errorf("#3955 is %+v in the set %v, want it unlinked and still in the set: it is on the issue's own branch", pr, pullRequestSetOf(t, pool, replayIssue))
		}
		closedAtRead(t, pool, apply, replayIssue, "#3955's link went, nothing of its set holding the close")
	})
}

// Replays OSSV-1034 (Verification v16 c-keyed 3rd test) in neutral names: pull request #4582 opens
// on legion/LEGION-1034 onto main, #4585 opens from the same branch onto
// scratch/LEGION-1034-c-mergebase and closes with no merge, and then the implementer completes
// implementing at the head of #4582. The issue moves to the next step of its task (testing), and
// the daemon sends no pull-request-missing notice.
//
// The fault it catches is keying pull_requests by (issue, branch), under which #4585 replaced
// #4582 and its close left the issue holding only the closed row, stranding the implementer's
// completion in implementing.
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
