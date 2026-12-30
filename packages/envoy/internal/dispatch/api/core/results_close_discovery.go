package core

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/poolguard"
)

type closeResultsDiscovery struct {
	*ComparisonReader
	answers           delivery.HeadAnswers
	carried           delivery.BranchCarry
	messages          delivery.CommitMessageReads
	readThroughs      map[[3]string]struct{}
	askedPulls        map[[2]string]bool
	answeredElsewhere map[[2]string]bool
	completionMark    uint64
	eventsArrive      *bool
	fills             *mergeTimeFills
	headGeneration    uint64
	branchFetches     map[[3]string]*delivery.BranchComparison
}

func (c *ComparisonReader) useCloseDiscovery() {
	c.closeDiscovery = &closeResultsDiscovery{
		ComparisonReader: c,
		readThroughs:     make(map[[3]string]struct{}),
		askedPulls:       make(map[[2]string]bool),
		completionMark:   c.server.CommitPulls.Completions(),
	}
	close := c.closeDiscovery
	close.fills = &mergeTimeFills{readOnly: c.readOnly, answers: &close.answers, messages: &close.messages}
}

func (c *ComparisonReader) headAnswers() delivery.HeadAnswers {
	if c.closeDiscovery != nil {
		return c.closeDiscovery.answers
	}
	return delivery.HeadAnswers{}
}

func (c *closeResultsDiscovery) prefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	c.branchFetches = nil
	if c.at != NoCommitNamed || check.When == docs.CheckWhenBeforeMerge || compared.reason != "" ||
		compared.unread != "" || compared.mergeUnread != "" ||
		len(compared.bases) != 1 || compared.branchMerge.state == mergeAbsent {
		return
	}
	own := c.repos[check.IssueKey]
	if !own.answered || own.Repo == nil {
		return
	}
	repo := *own.Repo
	basis := compared.bases[0]
	if named := c.defaults[repo]; basis.Repo != "" || named.read != delivery.RepositoryReadable || named.branch != basis.Branch {
		return
	}
	var keys [][3]string
	planned := map[[3]string]bool{}
	for _, result := range check.Results {
		key := [3]string{repo, basis.Branch, result.CommitSHA}
		if result.CommitRepo != nil || compared.derivedAt(result) != nil || planned[key] ||
			compared.exactRefs[[3]string{strings.ToLower(repo), basis.Branch, result.CommitSHA}] {
			continue
		}
		if _, answered := c.commits[key]; answered {
			continue
		}
		planned[key] = true
		keys = append(keys, key)
	}
	if len(keys) < 2 {
		return
	}
	var carry *delivery.BranchCarry
	if c.readOnly {
		carry = &c.carried
	}
	reads := make([]*delivery.BranchComparison, len(keys))
	fetchSideBySide(ctx, len(keys), func(fetchCtx context.Context, index int) {
		key := keys[index]
		reads[index] = c.server.Branches.PrefetchDefaultBranchCommit(
			fetchCtx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(),
			c.answers, carry, key[0], key[1], key[2], c.server.ResultsNow())
	})
	c.branchFetches = make(map[[3]string]*delivery.BranchComparison, len(keys))
	for index, key := range keys {
		if reads[index] != nil {
			c.branchFetches[key] = reads[index]
		}
	}
}

func fetchSideBySide(ctx context.Context, count int, fetch func(ctx context.Context, index int)) {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(resultsReadConcurrency)
	for index := range count {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			if fetchCtx, err := poolguard.ForConcurrentRead(groupCtx); err == nil && fetchCtx.Err() == nil {
				fetch(fetchCtx, index)
			}
			return nil
		})
	}
	_ = group.Wait()
}

func (c *closeResultsDiscovery) learn(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != NoCommitNamed {
		return
	}
	c.learnDocs(checks)
	reads := c.prefetchCommitPulls(ctx, checks)
	if c.server.ResultsPrefetched != nil {
		c.server.ResultsPrefetched()
	}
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
			if basis, _ := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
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
}

const KeepFetchedBound = 30 * time.Second

func (c *closeResultsDiscovery) keepFetched(ctx context.Context, reads map[[2]string]commitPullRead) {
	if c.readOnly || len(reads) == 0 {
		return
	}
	keeping, cancel := c.server.Clock().WithTimeout(context.WithoutCancel(ctx), KeepFetchedBound)
	defer cancel()
	pairs := slices.SortedFunc(maps.Keys(reads), func(a, b [2]string) int {
		return cmp.Compare(reads[a].order, reads[b].order)
	})
	for _, pair := range pairs {
		read := reads[pair]
		if _, asked := c.askedPulls[pair]; asked || !read.whole {
			continue
		}
		if keeping.Err() != nil {
			return
		}
		stored, unattributed, err := c.headStoredAt(keeping, pair[0], pair[1], read.issue)
		if err != nil || (stored && !unattributed) {
			continue
		}
		claimed := c.server.ResultsNow()
		if !c.server.CommitPulls.Claim(pair[0], pair[1], claimed) {
			continue
		}
		if c.storeClaimed(keeping, keeping, pair[0], pair[1], read.issue, claimed, read).cancelled {
			return
		}
	}
}

type commitPullRead struct {
	repo, sha, issue string
	order            int
	pulls            delivery.CommitPulls
	err              error
	fetched, whole   bool
}

func (c *closeResultsDiscovery) prefetchCommitPulls(ctx context.Context, checks []displaymodel.CheckBlock) map[[2]string]commitPullRead {
	if c.server.Deps.ResultsGitHubForAPI() == nil {
		return nil
	}
	c.readAnsweredElsewhere(ctx, checks)
	var reads []commitPullRead
	planned := map[[2]string]bool{}
	walked := map[[3]string]bool{}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if basis, _ := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
				continue
			}
			walk := c.readThroughKey(ctx, result)
			if walked[walk] {
				continue
			}
			walked[walk] = true
			repo, read := c.readThroughRepository(ctx, result)
			key := [2]string{repo, result.CommitSHA}
			if read != delivery.RepositoryReadable || planned[key] {
				continue
			}
			planned[key] = true
			if c.server.CommitPulls.Refuses(repo, result.CommitSHA, c.server.ResultsNow()) || c.answeredElsewhereHolds(repo, result.CommitSHA) {
				continue
			}
			stored, unattributed, err := delivery.HeadStoredAt(c.server.storedHeadsReadOn(ctx, repo, result.CommitSHA),
				c.server.Deps.Store.Pool, repo, result.CommitSHA, result.CheckIssueKey, c.answers)
			if err == nil && (!stored || unattributed) {
				reads = append(reads, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey, order: len(reads)})
			}
		}
	}
	if len(reads) == 0 {
		return nil
	}
	fetchSideBySide(ctx, len(reads), func(fetchCtx context.Context, index int) {
		read := &reads[index]
		read.pulls, read.err = c.server.Deps.Attributor.ReadCommitPulls(
			fetchCtx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), &c.messages, read.repo, read.sha, c.server.ResultsNow())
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

func (c *closeResultsDiscovery) readAnsweredElsewhere(ctx context.Context, checks []displaymodel.CheckBlock) {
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
	answered, err := delivery.AnsweredCommitPulls(ctx, c.server.Deps.Store.Pool, slices.Compact(shas), c.server.ResultsNow())
	if err != nil {
		slog.Warn("dispatch: read which result commits' pull requests a read of any process stored", "error", err)
		return
	}
	c.answeredElsewhere = answered
}

func (c *closeResultsDiscovery) answeredElsewhereHolds(repo, sha string) bool {
	held, answered := c.answeredElsewhere[[2]string{strings.ToLower(repo), sha}]
	if !answered {
		return false
	}
	return !held || !c.server.Branches.RepositoryFacts(c.branchCarry(), repo).Renamed
}

func (c *closeResultsDiscovery) branchCarry() *delivery.BranchCarry {
	if c.readOnly {
		return &c.carried
	}
	return nil
}

func (c *closeResultsDiscovery) readThroughHead(ctx context.Context, result displaymodel.CheckResult, reads map[[2]string]commitPullRead) bool {
	if c.server.Deps.ResultsGitHubForAPI() == nil {
		return false
	}
	issue, sha := result.CheckIssueKey, result.CommitSHA
	repo, read := c.readThroughRepository(ctx, result)
	switch read {
	case delivery.RepositoryReadFailed:
		c.discoveryFailed(issue, repo, readCause{key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}, err: errStoredHeadIncomplete})
		return true
	case delivery.RepositoryUnseen:
		return false
	}
	if c.server.ResultsReadingThrough != nil {
		c.server.ResultsReadingThrough(ctx, repo, sha)
	}
	stored, unattributed, err := c.headStoredAt(ctx, repo, sha, issue)
	switch {
	case err != nil:
		c.discoveryFailed(issue, repo, readCause{key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}, err: errStoredHeadIncomplete})
		return true
	case stored && !unattributed:
		return true
	}
	pair := [2]string{repo, sha}
	if failed, asked := c.askedPulls[pair]; asked {
		if failed || unattributed {
			c.discoveryFailed(issue, repo, readCause{key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}, err: errStoredHeadIncomplete})
			return true
		}
		return false
	}
	if c.server.ResultsClaiming != nil {
		c.server.ResultsClaiming(ctx, repo, sha)
	}
	discovered := c.discover(ctx, repo, sha, issue, reads[pair])
	if discovered.cancelled {
		return false
	}
	c.askedPulls[pair] = discovered.failed
	failed := discovered.failed
	if !failed && (unattributed || discovered.recheck || c.storedPredicates != nil) {
		_, stillUnattributed, err := c.headStoredAt(ctx, repo, sha, issue)
		failed = err != nil || stillUnattributed
	}
	if failed {
		c.discoveryFailed(issue, repo, readCause{key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}, err: errStoredHeadIncomplete})
	}
	return discovered.learned || failed
}

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
}

func (c *closeResultsDiscovery) discover(ctx context.Context, repo, sha, issue string, read commitPullRead) commitDiscovery {
	if c.answeredElsewhereHolds(repo, sha) {
		return commitDiscovery{}
	}
	now := c.server.ResultsNow()
	if !c.readOnly && c.server.CommitPulls.Claim(repo, sha, now) {
		if c.server.ResultsClaimed != nil {
			c.server.ResultsClaimed(ctx, repo, sha)
		}
		return c.storeClaimed(ctx, nil, repo, sha, issue, now, read)
	}
	switch c.server.CommitPulls.Held(repo, sha, now) {
	case delivery.CommitPullCompleted:
		if !c.server.CommitPulls.CompletedSince(repo, sha, now, c.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		return commitDiscovery{failed: true}
	}
	return c.answerAlone(ctx, repo, sha, issue, now, read)
}

func (c *closeResultsDiscovery) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		return c.server.Deps.Attributor.ReadCommitPulls(
			ctx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), &c.messages, repo, sha, now)
	}
	for index := range read.pulls.Heads {
		if read.pulls.Heads[index].CheckedAt != nil {
			read.pulls.Heads[index].CheckedAt = &now
		}
	}
	return read.pulls, read.err
}

func (c *closeResultsDiscovery) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
	claims := &c.server.CommitPulls
	pulls, readErr := c.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, c.server.Deps.Store.Pool, c.server.Deps.Events, pulls)
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	if storeErr == nil && readErr == nil {
		if err := delivery.RecordCommitPullCoverage(ctx, c.server.Deps.Store.Pool, repo, sha, "read", claimed); err != nil {
			slog.Warn("dispatch: store the coverage of a close check result commit", "repo", repo, "commit", sha, "error", err)
		}
	}
	if storeErr == nil && c.server.ResultsStored != nil {
		c.server.ResultsStored(ctx, repo, sha)
	}
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
	}
	failed := readErr != nil || unattributedPast(pulls, sha, issue)
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			"repo", repo, "commit", sha, "error", storeErr)
		c.answers.Add(pulls)
		if failed {
			claims.Fail(repo, sha, claimed)
			return commitDiscovery{learned: true, failed: true}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha)}
	case failed:
		claims.Fail(repo, sha, claimed)
		return commitDiscovery{learned: written > 0, failed: true}
	case !pulls.AtHead && c.holdsUntilHeadMoves(ctx, repo, pulls):
		if _, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, delivery.CommitPullHeldUntil(sha, claimed))
		}
	case written > 0 && !pulls.AtHead:
		if until, accepted := claims.Settle(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	default:
		if until, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	}
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha)}
}

func (c *closeResultsDiscovery) holdsUntilHeadMoves(ctx context.Context, repo string, pulls delivery.CommitPulls) bool {
	if pulls.OtherBase {
		return false
	}
	if facts := c.server.Branches.RepositoryFacts(c.branchCarry(), repo); facts.Fork || facts.Renamed {
		return false
	}
	if c.eventsArrive == nil {
		arrive, err := delivery.PullRequestEventsArrive(ctx, c.server.Deps.Store.Pool)
		if err != nil {
			slog.Warn("dispatch: read whether GitHub's pull request deliveries arrive", "error", err)
			if ctx.Err() != nil {
				return false
			}
		}
		c.eventsArrive = &arrive
	}
	return *c.eventsArrive
}

const RecordAnsweredBound = 5 * time.Second

func (c *closeResultsDiscovery) recordAnswered(ctx, recordOn context.Context, repo, sha string, notBefore time.Time) {
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = c.server.Clock().WithTimeout(context.WithoutCancel(ctx), RecordAnsweredBound)
		defer cancel()
	}
	renamed := c.server.Branches.RepositoryFacts(c.branchCarry(), repo).Renamed
	if err := delivery.RecordCommitPullAnswered(recordOn, c.server.Deps.Store.Pool, repo, sha, notBefore, c.server.ResultsNow(), renamed); err != nil {
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			"repo", repo, "commit", sha, "error", err)
	}
}

func (c *closeResultsDiscovery) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, readErr := c.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	c.answers.Add(pulls)
	learned := len(pulls.Heads) > 0
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
		return commitDiscovery{learned: learned, failed: true}
	}
	if unattributedPast(pulls, sha, issue) {
		return commitDiscovery{learned: learned, failed: true}
	}
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha)}
}

func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA == sha && !head.AttributionComplete
	})
}

func unattributedPast(pulls delivery.CommitPulls, sha, issueKey string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA != sha &&
			!head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issueKey)
	})
}

func logFailedDiscovery(repo, sha string, err error) {
	slog.Info("dispatch: GitHub did not answer the pull requests of a result's commit",
		"repo", repo, "commit", sha, "error", err)
}

func (c *closeResultsDiscovery) readThroughRepository(ctx context.Context, result displaymodel.CheckResult) (string, delivery.RepositoryRead) {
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

func (c *closeResultsDiscovery) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	ctx = c.server.storedHeadsReadOn(ctx, repo, sha)
	q := c.server.Deps.Store.Pool
	if c.storedPredicates == nil {
		return delivery.HeadStoredAt(ctx, q, repo, sha, issueKey, c.answers)
	}
	heads, err := delivery.StoredHeadsAt(ctx, q, repo, sha, issueKey, c.answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit", "repo", repo, "commit", sha, "error", err)
		return false, false, err
	}
	c.storedPredicates[storedHeadScope{issue: issueKey, repo: strings.ToLower(repo), commit: sha}] = heads
	return len(heads) != 0, slices.ContainsFunc(heads, func(head delivery.StoredHead) bool { return head.Unattributed }), nil
}

func (c *closeResultsDiscovery) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, memoized := c.defaults[repo]; memoized {
		return answer.branch, answer.read
	}
	var answer defaultBranchAnswer
	if c.readOnly {
		answer.branch, answer.read = c.server.Branches.ReadDefaultBranchOf(ctx,
			c.server.Deps.ResultsGitHubForAPI(), &c.carried, repo, c.server.ResultsNow())
	} else {
		stored, held, err := closeStoredDefaultBranch(c.server.resultsReadOn(ctx, dependencyDefaultBranch), c.server.Deps.Store.Pool, repo)
		answer = stored
		switch {
		case err != nil:
			slog.Warn("dispatch: read the default branch for close checks", "repo", repo, "error", err)
		case !held:
			branch, read := c.server.Branches.DefaultBranchOf(ctx,
				c.server.Deps.ResultsGitHubForAPI(), c.server.BranchWrite(), repo, c.server.ResultsNow())
			if read == delivery.RepositoryReadable && branch != "" {
				answer = defaultBranchAnswer{branch: branch, read: read}
			}
		}
	}
	c.defaults[repo] = answer
	return answer.branch, answer.read
}

func closeStoredDefaultBranch(ctx context.Context, q Queryer, repo string) (defaultBranchAnswer, bool, error) {
	stored, _, err := delivery.StoredDefaultBranch(ctx, q, repo)
	switch {
	case err != nil:
		return defaultBranchAnswer{read: delivery.RepositoryReadFailed}, false, err
	case stored.Branch != "":
		return defaultBranchAnswer{branch: stored.Branch, read: delivery.RepositoryReadable}, true, nil
	case stored.RefusedCause != "":
		return defaultBranchAnswer{read: delivery.RepositoryUnseen}, true, nil
	default:
		return defaultBranchAnswer{read: delivery.RepositoryReadFailed}, false, nil
	}
}

func (c *closeResultsDiscovery) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	if compared, memoized := c.commits[memo]; memoized {
		return compared.answer
	}
	var carry *delivery.BranchCarry
	write := c.server.BranchWrite()
	if c.readOnly {
		carry, write = &c.carried, nil
	}
	answer, stored := c.server.Branches.ObserveCommitOnBranch(
		ctx, write, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), c.answers,
		carry, repo, branch, sha, c.server.ResultsNow(), c.branchFetches[memo])
	delete(c.branchFetches, memo)
	c.commits[memo] = comparedBranchCommit{answer: answer, observed: &stored}
	return answer
}

type mergeTimeFills struct {
	refreshed  map[mergeRow]refreshedMerge
	readOnly   bool
	answers    *delivery.HeadAnswers
	messages   *delivery.CommitMessageReads
	generation uint64
}

type refreshedMerge struct {
	pull  delivery.MergedPullRequest
	found bool
}

func (s *Server) fillMergeTimes(ctx context.Context, fills *mergeTimeFills, rows []delivery.MergeTime) (ordered bool) {
	if len(rows) < 2 {
		return true
	}
	for index := range rows {
		row := &rows[index]
		if row.MergedAt == nil {
			if _, refreshed := fills.refreshed[mergeRowOf(row.Repo, row.Number)]; refreshed || row.AttributionRule < delivery.AttributionRuleVersion {
				row.MergedAt = s.refreshMerge(ctx, fills, row.Repo, row.Number).pull.MergedAt
			}
		}
		if row.MergedAt == nil {
			return false
		}
	}
	return true
}

func (s *Server) refreshMerge(ctx context.Context, fills *mergeTimeFills, repo string, number int) refreshedMerge {
	key := mergeRowOf(repo, number)
	if learned, refreshed := fills.refreshed[key]; refreshed {
		return learned
	}
	var refreshErr error
	if fills.readOnly {
		pulls, err := s.Deps.Attributor.ReadPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), fills.messages, repo, number, s.ResultsNow(), *fills.answers)
		fills.answers.Add(pulls)
		refreshErr = err
	} else {
		refreshErr = s.Deps.Attributor.RefreshPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), s.Deps.Events, fills.messages, repo, number, s.ResultsNow())
	}
	if refreshErr != nil {
		slog.Warn("dispatch: refresh a merged pull request a results read orders", "repo", repo, "number", number, "error", refreshErr)
	}
	var learned refreshedMerge
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.Deps.Store.Pool, repo, number, *fills.answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", "repo", repo, "number", number, "error", err)
	} else {
		learned = refreshedMerge{pull: pull, found: found}
	}
	if fills.refreshed == nil {
		fills.refreshed = map[mergeRow]refreshedMerge{}
	}
	fills.refreshed[key] = learned
	fills.generation++
	return learned
}

func (c *ComparisonReader) mergeGeneration() uint64 {
	if c.closeDiscovery == nil {
		return 0
	}
	return c.closeDiscovery.fills.generation
}

func (c *ComparisonReader) clearMovedCloseComparisons() {
	if c.closeDiscovery != nil && c.closeDiscovery.headGeneration != c.mergeGeneration() {
		c.clearHeadComparisons()
	}
}
