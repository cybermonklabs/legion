package checkkit

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (c *ComparisonReader) Learn(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != NoCommitNamed {
		return
	}
	c.learnDocs(checks)
	reads := c.prefetchCommitPulls(ctx, checks)
	c.server.Hooks.AfterResultsPrefetch()
	if len(reads) > 0 {
		c.clearHeadComparisons()
	}
	learned := false
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil {
				continue
			}
			key := c.readThroughKey(ctx, result)
			if _, asked := c.readThroughs[key]; asked {
				continue
			}
			c.readThroughs[key] = struct{}{}
			if ctx.Err() == nil && c.readThroughHead(ctx, result, reads) {
				learned = true
			}
		}
	}
	if learned {
		c.clearHeadComparisons()
	}
	if ctx.Err() != nil {
		c.keepFetched(ctx, reads)
	}
	if c.recordedAnswer {
		c.sweepAnswered(ctx)
	}
}

func (c *ComparisonReader) sweepAnswered(ctx context.Context) {
	ctx, cancel := c.server.Clock().WithTimeout(context.WithoutCancel(ctx), RecordAnsweredBound)
	defer cancel()
	if err := delivery.SweepCommitPullReads(ctx, c.server.StoreOf(ctx).Pool, Of(c.server).ResultsNow()); err != nil {
		slog.Warn("dispatch: sweep the ended holds of result commits' pull requests", apirefusal.LogFields(err)...)
	}
}

func (c *ComparisonReader) learnDocs(checks []displaymodel.CheckBlock) {
	grouped := make(map[string][]checkapply.Check)
	converted := CheckapplyChecks(checks)
	for i, check := range checks {
		grouped[check.IssueKey] = append(grouped[check.IssueKey], converted[i])
	}
	for issue, blocks := range grouped {
		c.docs[issue] = checkapply.DocOf(blocks)
	}
}

func (c *ComparisonReader) appliesTo(issueKey, repo, branch string) []string {
	key := applyKey{issue: issueKey, repo: strings.ToLower(repo), branch: branch}
	if checks, ok := c.applying[key]; ok {
		return checks
	}
	checks := checkapply.ChecksForPR(c.docs[issueKey], repo, branch)
	c.applying[key] = checks
	return checks
}

const KeepFetchedBound = 30 * time.Second

func (c *ComparisonReader) keepFetched(ctx context.Context, reads map[[2]string]commitPullRead) {
	if c.ReadOnly || len(reads) == 0 {
		return
	}
	keeping, cancel := c.server.Clock().WithTimeout(context.WithoutCancel(ctx), KeepFetchedBound)
	defer cancel()
	pairs := slices.SortedFunc(maps.Keys(reads), func(a, b [2]string) int {
		return cmp.Compare(reads[a].order, reads[b].order)
	})
	for _, pair := range pairs {
		read := reads[pair]
		if _, asked := c.AskedPulls[pair]; asked || !read.whole {
			continue
		}
		if keeping.Err() != nil {
			return
		}
		stored, unattributed, err := c.headStoredAt(keeping, pair[0], pair[1], read.issue)
		if err != nil || (stored && !unattributed) {
			continue
		}
		claimed := Of(c.server).ResultsNow()
		if !c.server.CommitPulls.Claim(pair[0], pair[1], claimed) {
			continue
		}
		if c.storeClaimed(keeping, keeping, pair[0], pair[1], read.issue, claimed, read).cancelled {
			return
		}
	}
}

func (c *ComparisonReader) readThroughKey(ctx context.Context, result displaymodel.CheckResult) [3]string {
	return [3]string{result.CheckIssueKey, c.commitRepositoryName(ctx, result.CheckIssueKey, result.CommitRepo), result.CommitSHA}
}

type commitPullRead struct {
	repo, sha, issue string
	order            int
	pulls            delivery.CommitPulls
	err              error
	fetched, whole   bool
}

func (c *ComparisonReader) prefetchCommitPulls(ctx context.Context, checks []displaymodel.CheckBlock) map[[2]string]commitPullRead {
	if c.server.Deps.ResultsGitHubForAPI() == nil {
		return nil
	}
	c.readAnsweredElsewhere(ctx, checks)
	commits := c.commitsToReadThrough(ctx, checks)
	c.readStoredHeads(ctx, commits)
	var reads []commitPullRead
	planned := map[[2]string]bool{}
	for _, commit := range commits {
		key := [2]string{commit.Repo, commit.SHA}
		if planned[key] {
			continue
		}
		planned[key] = true
		if _, asked := c.AskedPulls[key]; asked {
			continue
		}
		if c.server.CommitPulls.Refuses(commit.Repo, commit.SHA, Of(c.server).ResultsNow()) || c.answeredElsewhereHolds(commit.Repo, commit.SHA) {
			continue
		}
		if head, read := c.storedHeads[commit]; read && (!head.Stored || head.Unattributed) {
			reads = append(reads, commitPullRead{repo: commit.Repo, sha: commit.SHA, issue: commit.IssueKey, order: len(reads)})
		}
	}
	if len(reads) == 0 {
		return nil
	}
	fetchSideBySide(ctx, commitPullReadConcurrency, len(reads), func(fetchCtx context.Context, index int) {
		read := &reads[index]
		read.pulls, read.err = c.readCommitPulls(fetchCtx, read.repo, read.sha, Of(c.server).ResultsNow())
		read.fetched, read.whole = true, fetchCtx.Err() == nil
	})
	fetched := make(map[[2]string]commitPullRead, len(reads))
	for _, read := range reads {
		if read.fetched {
			fetched[[2]string{read.repo, read.sha}] = read
		}
	}
	return fetched
}

func (c *ComparisonReader) commitsToReadThrough(ctx context.Context, checks []displaymodel.CheckBlock) []delivery.CommitOfIssue {
	var commits []delivery.CommitOfIssue
	walked := map[[3]string]bool{}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil {
				continue
			}
			walk := c.readThroughKey(ctx, result)
			if walked[walk] {
				continue
			}
			walked[walk] = true
			if repo, read := c.readThroughRepository(ctx, result); read == delivery.RepositoryReadable {
				commits = append(commits, delivery.CommitOfIssue{Repo: repo, SHA: result.CommitSHA, IssueKey: result.CheckIssueKey})
			}
		}
	}
	return commits
}

func (c *ComparisonReader) readStoredHeads(ctx context.Context, commits []delivery.CommitOfIssue) {
	c.storedHeads = nil
	heads, err := delivery.HeadsStoredAt(ctx, c.server.StoreOf(ctx).Pool, commits, c.Answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of the results' commits", apirefusal.LogFields(err)...)
		return
	}
	c.storedHeads = make(map[delivery.CommitOfIssue]delivery.StoredHead, len(commits))
	for index, commit := range commits {
		c.storedHeads[commit] = heads[index]
	}
}

// headSettled answers from readStoredHeads only where no later write can matter to this read: a commit that a pull request
// attributed to its issue already heads, or one whose pull requests a read of any process stored.
func (c *ComparisonReader) headSettled(commit delivery.CommitOfIssue) (stored, settled bool) {
	head, read := c.storedHeads[commit]
	if !read {
		return false, false
	}
	if head.Stored {
		return true, !head.Unattributed
	}
	return false, c.answeredElsewhereHolds(commit.Repo, commit.SHA)
}

func (c *ComparisonReader) readAnsweredElsewhere(ctx context.Context, checks []displaymodel.CheckBlock) {
	var shas []string
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		for _, result := range check.Results {
			shas = append(shas, result.CommitSHA)
		}
	}
	if len(shas) == 0 {
		return
	}
	slices.Sort(shas)
	answered, err := delivery.AnsweredCommitPulls(ctx, c.server.StoreOf(ctx).Pool, slices.Compact(shas), Of(c.server).ResultsNow())
	if err != nil {
		slog.Warn("dispatch: read which result commits' pull requests a read of any process stored", apirefusal.LogFields(err)...)
		return
	}
	c.answeredElsewhere = answered
}

func (c *ComparisonReader) answeredElsewhereHolds(repo, sha string) bool {
	held, answered := c.answeredElsewhere[[2]string{strings.ToLower(repo), sha}]
	if !answered {
		return false
	}
	return !held || !c.nameMoved(repo)
}

func (c *ComparisonReader) nameMoved(repo string) bool {
	facts := c.server.Branches.RepositoryFacts(c.branchCarry(), repo)
	return facts.Fork || facts.Renamed
}

func (c *ComparisonReader) readThroughHead(ctx context.Context, result displaymodel.CheckResult, reads map[[2]string]commitPullRead) bool {
	if c.server.Deps.ResultsGitHubForAPI() == nil {
		return false
	}
	issue, sha := result.CheckIssueKey, result.CommitSHA
	repo, read := c.readThroughRepository(ctx, result)
	switch read {
	case delivery.RepositoryReadFailed:
		c.discoveryFailed(issue, repo)
		return true
	case delivery.RepositoryUnseen, delivery.RepositoryNoReader:
		return false
	}
	c.server.Hooks.BeforeResultsReadThrough(ctx, repo, sha)
	var unattributed bool
	var err error
	stored, settled := c.headSettled(delivery.CommitOfIssue{Repo: repo, SHA: sha, IssueKey: issue})
	if !settled {
		stored, unattributed, err = c.headStoredAt(ctx, repo, sha, issue)
	}
	switch {
	case err != nil:
		c.discoveryFailed(issue, repo)
		return true
	case stored && !unattributed:
		return true
	}
	pair := [2]string{repo, sha}
	if failed, asked := c.AskedPulls[pair]; asked {
		if failed || unattributed {
			c.discoveryFailed(issue, repo)
			return true
		}
		return false
	}
	c.server.Hooks.BeforeResultsClaim(ctx, repo, sha)
	discovered := c.discover(ctx, repo, sha, issue, reads[pair])
	if discovered.cancelled {
		return false
	}
	if discovered.learned {
		c.storedHeads = nil
	}
	c.AskedPulls[pair] = discovered.failed
	failed := discovered.failed
	if !failed && (unattributed || discovered.recheck) {
		_, stillUnattributed, err := c.headStoredAt(ctx, repo, sha, issue)
		failed = err != nil || stillUnattributed
	}
	if failed {
		c.discoveryFailed(issue, repo)
	}
	return discovered.learned || failed
}

func (c *ComparisonReader) discoveryFailed(issueKey, repo string) {
	if c.failedDiscoveries == nil {
		c.failedDiscoveries = map[string]map[string]bool{}
	}
	repos := c.failedDiscoveries[issueKey]
	if repos == nil {
		repos = map[string]bool{}
		c.failedDiscoveries[issueKey] = repos
	}
	repos[strings.ToLower(repo)] = true
}

func (c *ComparisonReader) discoveryFailedFor(issueKey, scope string) bool {
	repos := c.failedDiscoveries[issueKey]
	if scope == "" {
		return len(repos) > 0
	}
	return repos[scope]
}

func (c *ComparisonReader) readThroughRepository(ctx context.Context, result displaymodel.CheckResult) (string, delivery.RepositoryRead) {
	if owner := c.commitRepositoryOf(ctx, result.CheckIssueKey, result.CommitRepo); owner.linked != "" {
		return owner.linked, owner.read
	}
	repo, answered := c.RepositoryOf(ctx, result.CheckIssueKey)
	if !answered || repo == nil {
		return "", delivery.RepositoryUnseen
	}
	_, read := c.defaultBranchIn(ctx, *repo)
	return *repo, read
}

func (c *ComparisonReader) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	stored, unattributed, err = delivery.HeadStoredAt(c.server.Hooks.BeforeStoredHeadsRead(ctx, repo, sha), c.server.StoreOf(ctx).Pool, repo, sha, issueKey, c.Answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
	return stored, unattributed, err
}
