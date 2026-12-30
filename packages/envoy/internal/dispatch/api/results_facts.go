package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

type checkFacts interface {
	Discovers() bool
	Prepare(ctx context.Context, checks []displaymodel.CheckBlock) bool
	KeepFetched(ctx context.Context)
	Heads(ctx context.Context, issue string) ([]delivery.AttributedHead, error)
	NewestHead(ctx context.Context, issue string) (delivery.NewestHead, bool, error)
	Predicate(ctx context.Context, repo, sha, issue string) predicateAnswer
	IssueRepository(ctx context.Context, issue string) repositoryAnswer
	OnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer
	ExactOnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer
	PrefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison)
	Merges(ctx context.Context, issue string) ([]delivery.MergedPullRequest, error)
	MergesIn(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, error)
	LinkedRepositories(ctx context.Context, issue string) ([]linkedRepository, error)
	Landings(ctx context.Context, repo, branch string) ([]delivery.MergedPullRequest, error)
	MergedPull(ctx context.Context, repo string, number int) (learned refreshedMerge, refreshed bool)
	MergedRow(ctx context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error)
	ContainingMerges(ctx context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error)
	Uncontained(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error)
	Holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer
	DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead)
	CI(ctx context.Context, issue string, proved []provedCI, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error)
	Deploys(ctx context.Context, repo string) currentDeploysAnswer
}

type predicateAnswer struct {
	learned, failed bool
}

var errCloseFactMissing = errors.New("the close's snapshot holds no answer of a fact its decision reads")

type closeKeySet struct {
	heads    map[delivery.CloseHeadQuery]bool
	branches map[delivery.CloseBranchQuery]bool
	landings map[delivery.CloseLandingQuery]bool
	merged   map[delivery.CloseMergedQuery]bool
	holds    map[delivery.CloseHoldQuery]bool
}

func addKey[K comparable](set *map[K]bool, key K) {
	if *set == nil {
		*set = map[K]bool{}
	}
	(*set)[key] = true
}

func (k *closeKeySet) head(repo, sha string) {
	if k != nil {
		addKey(&k.heads, delivery.CloseHeadQuery{Repo: strings.ToLower(repo), Commit: sha})
	}
}

func (k *closeKeySet) branch(repo, branch, sha string) {
	if k != nil {
		addKey(&k.branches, delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha})
	}
}

func (k *closeKeySet) landing(repo, branch, merge string) {
	if k != nil {
		addKey(&k.landings, delivery.CloseLandingQuery{Repo: strings.ToLower(repo), Branch: branch, Merge: merge})
	}
}

func (k *closeKeySet) merge(repo string, number int) {
	if k != nil {
		addKey(&k.merged, delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number})
	}
}

func (k *closeKeySet) hold(repo, commit, merge string) {
	if k != nil {
		addKey(&k.holds, delivery.CloseHoldQuery{Repo: strings.ToLower(repo), Commit: commit, Merge: merge})
	}
}

func (k closeKeySet) size() int {
	return len(k.heads) + len(k.branches) + len(k.landings) + len(k.merged) + len(k.holds)
}

func (k *closeKeySet) add(other closeKeySet) {
	for key := range other.heads {
		addKey(&k.heads, key)
	}
	for key := range other.branches {
		addKey(&k.branches, key)
	}
	for key := range other.landings {
		addKey(&k.landings, key)
	}
	for key := range other.merged {
		addKey(&k.merged, key)
	}
	for key := range other.holds {
		addKey(&k.holds, key)
	}
}

func (k closeKeySet) clone() closeKeySet {
	var cloned closeKeySet
	cloned.add(k)
	return cloned
}

func (k closeKeySet) queries(edit *delivery.CloseBasisEdit) delivery.CloseFactQueries {
	return delivery.CloseFactQueries{
		Heads:    slices.Collect(maps.Keys(k.heads)),
		Branches: slices.Collect(maps.Keys(k.branches)),
		Landings: slices.Collect(maps.Keys(k.landings)),
		Merged:   slices.Collect(maps.Keys(k.merged)),
		Holds:    slices.Collect(maps.Keys(k.holds)),
		Edit:     edit,
	}
}

type factTrace struct {
	blocks []displaymodel.CheckBlock
}

func cloneCheckBlocks(blocks []displaymodel.CheckBlock) []displaymodel.CheckBlock {
	cloned := slices.Clone(blocks)
	for index := range cloned {
		cloned[index].Results = slices.Clone(cloned[index].Results)
	}
	return cloned
}

type liveFacts struct {
	server            *server
	reader            *comparisonReader
	trace             *factTrace
	readOnly          bool
	answers           delivery.HeadAnswers
	carried           delivery.BranchCarry
	messages          delivery.CommitMessageReads
	askedPulls        map[[2]string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
	storedShared      bool
	observed          map[delivery.CloseBranchQuery]delivery.BranchAnswer
	fetched           map[[2]string]commitPullRead
	request           *closeRequest
	gateHeads         *gateOpenHeads
}

func (f *liveFacts) requestOf(ctx context.Context) *closeRequest {
	if f.request == nil {
		f.request = closeRequestOf(ctx)
	}
	return f.request
}

func (f *liveFacts) branchCarry() *delivery.BranchCarry {
	if f.readOnly {
		return &f.carried
	}
	return nil
}

func (f *liveFacts) branchWrite() *delivery.BranchWrite {
	if f.readOnly {
		return nil
	}
	return f.server.branchWrite()
}

func (f *liveFacts) Discovers() bool {
	return f.server.deps.resultsGitHub() != nil
}

func (f *liveFacts) Prepare(ctx context.Context, checks []displaymodel.CheckBlock) bool {
	f.fetched = f.prefetchCommitPulls(ctx, checks)
	if f.server.resultsPrefetched != nil {
		f.server.resultsPrefetched()
	}
	return len(f.fetched) > 0
}

func (f *liveFacts) KeepFetched(ctx context.Context) {
	f.keepFetched(ctx, f.fetched)
}

func (f *liveFacts) Heads(ctx context.Context, issue string) ([]delivery.AttributedHead, error) {
	s := f.server
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, issue, f.answers, nil, nil)
	if err == nil && f.gateHeads != nil {
		heads, err = f.gateHeads.heads(ctx, s, issue, heads)
	}
	return heads, err
}

func (f *liveFacts) NewestHead(ctx context.Context, issue string) (delivery.NewestHead, bool, error) {
	return delivery.NewestPullRequestHead(ctx, f.server.deps.Store.Pool, issue, f.answers)
}

func (f *liveFacts) Predicate(ctx context.Context, repo, sha, issue string) predicateAnswer {
	return f.requestOf(ctx).keepPredicate(repo, sha, f.predicate(ctx, repo, sha, issue))
}

func (f *liveFacts) predicate(ctx context.Context, repo, sha, issue string) predicateAnswer {
	s := f.server
	if s.resultsReadingThrough != nil {
		s.resultsReadingThrough(ctx, repo, sha)
	}
	stored, unattributed, err := f.headStoredAt(ctx, repo, sha, issue)
	switch {
	case err != nil:
		return predicateAnswer{failed: true}
	case stored && !unattributed:
		return predicateAnswer{learned: true}
	}
	pair := [2]string{repo, sha}
	if failed, asked := f.askedPulls[pair]; asked {
		return predicateAnswer{failed: failed || unattributed}
	}
	if s.resultsClaiming != nil {
		s.resultsClaiming(ctx, repo, sha)
	}
	discovered := f.discover(ctx, repo, sha, issue, f.fetched[pair])
	if discovered.cancelled {
		return predicateAnswer{}
	}
	f.askedPulls[pair] = discovered.failed
	failed := discovered.failed
	if !failed && (unattributed || discovered.recheck) {
		_, unattributed, err = f.headStoredAt(ctx, repo, sha, issue)
		failed = err != nil || unattributed
	}
	return predicateAnswer{learned: discovered.learned || failed, failed: failed}
}

func (f *liveFacts) IssueRepository(ctx context.Context, issue string) repositoryAnswer {
	return checkIssueRepository(ctx, f.server.deps.Store.Pool, issue)
}

func (f *liveFacts) OnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	s := f.server
	request := f.requestOf(ctx)
	key := [3]string{strings.ToLower(repo), branch, sha}
	answer, asked, observed := s.branches.ApplyCommitOnBranch(
		ctx, f.branchWrite(), s.deps.Store.Pool, s.deps.resultsGitHub(), f.answers,
		f.branchCarry(), repo, branch, sha, s.resultsNow(), request.branches[key])
	if asked != nil && ctx.Err() == nil {
		keepAnswer(&request.branches, key, asked)
	}
	if observed.Read {
		if f.observed == nil {
			f.observed = map[delivery.CloseBranchQuery]delivery.BranchAnswer{}
		}
		f.observed[delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}] = observed.Answer
	}
	if observed.Stored {
		f.storedShared = true
	}
	return answer
}

func (f *liveFacts) fillOnBranch(ctx context.Context, repo, branch, sha string) (delivery.BranchAnswer, bool) {
	s := f.server
	request := f.requestOf(ctx)
	key := [3]string{strings.ToLower(repo), branch, sha}
	answer, asked, observed := s.branches.StoreCommitOnBranch(
		ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), f.answers,
		f.branchCarry(), repo, branch, sha, s.resultsNow(), request.branches[key])
	if asked != nil && ctx.Err() == nil {
		keepAnswer(&request.branches, key, asked)
	}
	if observed.Stored {
		f.storedShared = true
	}
	return answer, observed.Stored
}

func (f *liveFacts) ExactOnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	return f.server.exactBranchAnswer(ctx, repo, branch, sha)
}

func (f *liveFacts) PrefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	c := f.reader
	if c.at != noCommitNamed || check.When == docs.CheckWhenBeforeMerge || compared.reason != "" ||
		compared.unread != "" || compared.mergeUnread != "" ||
		len(compared.bases) != 1 || compared.branchMerge.state == mergeAbsent {
		return
	}
	own := c.repos[check.IssueKey]
	if !own.answered || own.repo == nil {
		return
	}
	repo := *own.repo
	basis := compared.bases[0]
	if named := c.defaults[strings.ToLower(repo)]; basis.Repo != "" || named.read != delivery.RepositoryReadable || named.branch != basis.Branch {
		return
	}
	request := f.requestOf(ctx)
	var keys [][3]string
	planned := map[[3]string]bool{}
	for _, result := range check.Results {
		key := [3]string{strings.ToLower(repo), basis.Branch, result.CommitSHA}
		if result.CommitRepo != nil || compared.derivedAt(result) != nil || planned[key] || compared.exactRefs[key] {
			continue
		}
		if _, answered := c.commits[key]; answered {
			continue
		}
		if _, held := request.branches[key]; held {
			continue
		}
		planned[key] = true
		keys = append(keys, key)
	}
	if len(keys) < 2 {
		return
	}
	s := f.server
	carry := f.branchCarry()
	reads := make([]*delivery.BranchComparison, len(keys))
	fetchSideBySide(ctx, len(keys), func(fetchCtx context.Context, index int) {
		key := keys[index]
		read := s.branches.PrefetchDefaultBranchCommit(
			fetchCtx, s.deps.Store.Pool, s.deps.resultsGitHub(),
			f.answers, carry, repo, key[1], key[2], s.resultsNow())
		if fetchCtx.Err() == nil {
			reads[index] = read
		}
	})
	for index, key := range keys {
		if reads[index] != nil {
			keepAnswer(&request.branches, key, reads[index])
		}
	}
}

func (f *liveFacts) Merges(ctx context.Context, issue string) ([]delivery.MergedPullRequest, error) {
	return f.server.deps.Attributor.MergeOfIssue(ctx, f.server.deps.Store.Pool, issue, f.answers)
}

func (f *liveFacts) MergesIn(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	return f.server.deps.Attributor.MergeIn(ctx, f.server.deps.Store.Pool, issue, repo, f.answers)
}

func (f *liveFacts) LinkedRepositories(ctx context.Context, issue string) ([]linkedRepository, error) {
	return f.server.linkedRepositories(ctx, f.server.deps.Store.Pool, issue)
}

func (f *liveFacts) Landings(ctx context.Context, repo, branch string) ([]delivery.MergedPullRequest, error) {
	return delivery.LandingOf(ctx, f.server.deps.Store.Pool, repo, branch, f.answers)
}

func (f *liveFacts) MergedPull(ctx context.Context, repo string, number int) (refreshedMerge, bool) {
	s := f.server
	now := s.resultsNow()
	var refreshErr error
	if f.readOnly {
		pulls, err := s.deps.Attributor.ReadPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), &f.messages, repo, number, now, f.answers)
		f.answers.Add(pulls)
		refreshErr = err
	} else {
		refreshErr = f.refreshMergedPull(ctx, repo, number)
	}
	if refreshErr != nil {
		slog.Warn("dispatch: refresh a merged pull request a results read orders", "repo", repo, "number", number, "error", refreshErr)
	}
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.deps.Store.Pool, repo, number, f.answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", "repo", repo, "number", number, "error", err)
		return refreshedMerge{}, true
	}
	return refreshedMerge{pull: pull, found: found}, true
}

func (f *liveFacts) fillMergedPull(ctx context.Context, repo string, number int) {
	if err := f.refreshMergedPull(ctx, repo, number); err != nil {
		slog.Warn("dispatch: refresh a merged pull request a close's stored view lacks", "repo", repo, "number", number, "error", err)
	}
}

func (f *liveFacts) refreshMergedPull(ctx context.Context, repo string, number int) error {
	if !f.requestOf(ctx).firstRefresh(mergeRowOf(repo, number)) {
		return nil
	}
	s := f.server
	f.storedShared = true
	return s.deps.Attributor.RefreshPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), s.deps.Events, &f.messages, repo, number, s.resultsNow())
}

func (f *liveFacts) MergedRow(ctx context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	return delivery.MergedPullRequestOf(ctx, f.server.deps.Store.Pool, repo, number, f.answers)
}

func (f *liveFacts) ContainingMerges(ctx context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error) {
	return childContainingMerges(ctx, f.server.deps.Store.Pool, issue, repo)
}

func (f *liveFacts) Uncontained(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error) {
	return delivery.WithoutContainedMerges(ctx, f.server.deps.Store.Pool, repo, pulls)
}

func (f *liveFacts) Holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	request := f.requestOf(ctx)
	key := [3]string{strings.ToLower(repo), commit, merge}
	s := f.server
	if answer, held := request.holds[key]; held {
		if answer != delivery.HoldUnknown {
			return answer
		}
		stored, err := delivery.StoredCommitHold(ctx, s.deps.Store.Pool, repo, commit, merge)
		if err != nil {
			slog.Warn("dispatch: read whether a commit holds a merge", "repo", repo, "commit", commit, "merge", merge, "error", err)
		}
		return stored
	}
	answer, stored := s.branches.CommitHolds(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), repo, commit, merge, s.resultsNow(), f.readOnly)
	if stored {
		f.storedShared = true
	}
	return keepAnswer(&request.holds, key, answer)
}

func (f *liveFacts) DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	return f.defaultBranch(ctx, repo, f.branchWrite())
}

func (f *liveFacts) fillDefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	return f.defaultBranch(ctx, repo, nil)
}

func (f *liveFacts) defaultBranch(ctx context.Context, repo string, write *delivery.BranchWrite) (string, delivery.RepositoryRead) {
	s := f.server
	if f.readOnly {
		return s.branches.ReadDefaultBranchOf(ctx, s.deps.resultsGitHub(), &f.carried, repo, s.resultsNow())
	}
	request := f.requestOf(ctx)
	key := strings.ToLower(repo)
	if answer, held := request.defaults[key]; held {
		return answer.branch, answer.read
	}
	branch, read := s.branches.DefaultBranchOf(ctx, s.deps.resultsGitHub(), write, repo, s.resultsNow())
	keepAnswer(&request.defaults, key, defaultBranchAnswer{branch: branch, read: read})
	return branch, read
}

func (f *liveFacts) CI(ctx context.Context, issue string, proved []provedCI, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	return f.server.answerCI(ctx, f.liveCI(ctx), f.reader.at, func(ctx context.Context) ([]delivery.AttributedHead, error) {
		return f.reader.attributedHeads(ctx, issue)
	}, issue, proved, gate)
}

func (f *liveFacts) liveCI(ctx context.Context) *ciSource {
	source := f.server.ciSourceOf(f.server.deps.Store.Pool, f.requestOf(ctx))
	source.requests = !f.readOnly
	return source
}

func (f *liveFacts) readMissedCI(ctx context.Context, issue string, misses []missedCI) bool {
	before := f.requestOf(ctx).ciAnswers()
	for _, miss := range misses {
		if _, err := f.server.answerCI(ctx, f.liveCI(ctx), noCommitNamed, func(context.Context) ([]delivery.AttributedHead, error) {
			return miss.attributed, nil
		}, issue, miss.proved, nil); err != nil {
			slog.Warn("dispatch: read the CI the close's stored view reads", "issue", issue, "error", err)
		}
	}
	return f.requestOf(ctx).ciAnswers() > before
}

func (f *liveFacts) Deploys(ctx context.Context, repo string) currentDeploysAnswer {
	var answer currentDeploysAnswer
	answer.deploys, answer.err = delivery.CurrentDeploys(ctx, f.server.deps.Store.Pool, repo)
	return answer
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

const keepFetchedBound = 30 * time.Second

func (f *liveFacts) keepFetched(ctx context.Context, reads map[[2]string]commitPullRead) {
	if f.readOnly || len(reads) == 0 {
		return
	}
	keeping, cancel := f.server.clock().WithTimeout(context.WithoutCancel(ctx), keepFetchedBound)
	defer cancel()
	pairs := slices.SortedFunc(maps.Keys(reads), func(a, b [2]string) int {
		return cmp.Compare(reads[a].order, reads[b].order)
	})
	for _, pair := range pairs {
		read := reads[pair]
		if _, asked := f.askedPulls[pair]; asked || !read.whole {
			continue
		}
		if keeping.Err() != nil {
			return
		}
		stored, unattributed, err := f.headStoredAt(keeping, pair[0], pair[1], read.issue)
		if err != nil || (stored && !unattributed) {
			continue
		}
		claimed := f.server.resultsNow()
		if !f.server.commitPulls.Claim(pair[0], pair[1], claimed) {
			continue
		}
		if f.storeClaimed(keeping, keeping, pair[0], pair[1], read.issue, claimed, read).cancelled {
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

func (f *liveFacts) prefetchCommitPulls(ctx context.Context, checks []displaymodel.CheckBlock) map[[2]string]commitPullRead {
	s := f.server
	if s.deps.resultsGitHub() == nil {
		return nil
	}
	c := f.reader
	f.readAnsweredElsewhere(ctx, checks)
	var reads []commitPullRead
	planned := map[[2]string]bool{}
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
			repo, read := c.readThroughRepository(ctx, result)
			key := [2]string{repo, result.CommitSHA}
			if read != delivery.RepositoryReadable || planned[key] {
				continue
			}
			planned[key] = true
			if s.commitPulls.Refuses(repo, result.CommitSHA, s.resultsNow()) || f.answeredElsewhereHolds(repo, result.CommitSHA) {
				continue
			}
			stored, unattributed, err := delivery.HeadStoredAt(s.storedHeadsReadOn(ctx, repo, result.CommitSHA),
				s.deps.Store.Pool, repo, result.CommitSHA, result.CheckIssueKey, f.answers)
			if err == nil && (!stored || unattributed) {
				reads = append(reads, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey, order: len(reads)})
			}
		}
	}
	if len(reads) == 0 {
		return nil
	}
	request := f.requestOf(ctx)
	var fetch []int
	for index := range reads {
		read := &reads[index]
		if held, answered := request.pullsAt(read.repo, read.sha); answered {
			read.pulls, read.err, read.fetched, read.whole = held.pulls, held.err, true, true
			continue
		}
		fetch = append(fetch, index)
	}
	fetchSideBySide(ctx, len(fetch), func(fetchCtx context.Context, at int) {
		read := &reads[fetch[at]]
		read.pulls, read.err = s.deps.Attributor.ReadCommitPulls(
			fetchCtx, s.deps.Store.Pool, s.deps.resultsGitHub(), &f.messages, read.repo, read.sha, s.resultsNow())
		read.fetched, read.whole = true, fetchCtx.Err() == nil
	})
	for _, index := range fetch {
		if read := reads[index]; read.whole {
			request.keepPulls(read.repo, read.sha, commitPullsAnswer{pulls: read.pulls, err: read.err})
		}
	}
	fetched := make(map[[2]string]commitPullRead, len(reads))
	for _, read := range reads {
		if read.fetched {
			fetched[[2]string{read.repo, read.sha}] = read
		}
	}
	return fetched
}

func (f *liveFacts) readAnsweredElsewhere(ctx context.Context, checks []displaymodel.CheckBlock) {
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
	answered, err := delivery.AnsweredCommitPulls(ctx, f.server.deps.Store.Pool, slices.Compact(shas), f.server.resultsNow())
	if err != nil {
		slog.Warn("dispatch: read which result commits' pull requests a read of any process stored", "error", err)
		return
	}
	f.answeredElsewhere = answered
}

func (f *liveFacts) answeredElsewhereHolds(repo, sha string) bool {
	held, answered := f.answeredElsewhere[[2]string{strings.ToLower(repo), sha}]
	if !answered {
		return false
	}
	return !held || !f.server.branches.RepositoryFacts(f.branchCarry(), repo).Renamed
}

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
}

func (f *liveFacts) discover(ctx context.Context, repo, sha, issue string, read commitPullRead) commitDiscovery {
	if f.answeredElsewhereHolds(repo, sha) {
		return commitDiscovery{}
	}
	s := f.server
	now := s.resultsNow()
	if !f.readOnly && s.commitPulls.Claim(repo, sha, now) {
		if s.resultsClaimed != nil {
			s.resultsClaimed(ctx, repo, sha)
		}
		return f.storeClaimed(ctx, nil, repo, sha, issue, now, read)
	}
	switch s.commitPulls.Held(repo, sha, now) {
	case delivery.CommitPullCompleted:
		if !s.commitPulls.CompletedSince(repo, sha, now, f.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		return commitDiscovery{failed: true}
	}
	return f.answerAlone(ctx, repo, sha, issue, now, read)
}

func (f *liveFacts) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		request := f.requestOf(ctx)
		held, answered := request.pullsAt(repo, sha)
		if !answered {
			s := f.server
			held.pulls, held.err = s.deps.Attributor.ReadCommitPulls(
				ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), &f.messages, repo, sha, now)
			request.keepPulls(repo, sha, held)
		}
		read.pulls, read.err = held.pulls, held.err
	}
	for index := range read.pulls.Heads {
		if read.pulls.Heads[index].CheckedAt != nil {
			read.pulls.Heads[index].CheckedAt = &now
		}
	}
	return read.pulls, read.err
}

func (f *liveFacts) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
	s := f.server
	claims := &s.commitPulls
	pulls, readErr := f.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, s.deps.Store.Pool, s.deps.Events, pulls)
	if written > 0 {
		f.storedShared = true
	}
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	if storeErr == nil && s.resultsStored != nil {
		s.resultsStored(ctx, repo, sha)
	}
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
	}
	failed := readErr != nil || unattributedPast(pulls, sha, issue)
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			"repo", repo, "commit", sha, "error", storeErr)
		f.answers.Add(pulls)
		if failed {
			claims.Fail(repo, sha, claimed)
			return commitDiscovery{learned: true, failed: true}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha)}
	case failed:
		claims.Fail(repo, sha, claimed)
		return commitDiscovery{learned: written > 0, failed: true}
	case !pulls.AtHead && f.holdsUntilHeadMoves(ctx, repo, pulls):
		if _, accepted := claims.Complete(repo, sha, claimed); accepted {
			f.recordAnswered(ctx, recordOn, repo, sha, delivery.CommitPullHeldUntil(sha, claimed))
		}
	case written > 0 && !pulls.AtHead:
		if until, accepted := claims.Settle(repo, sha, claimed); accepted {
			f.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	default:
		if until, accepted := claims.Complete(repo, sha, claimed); accepted {
			f.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	}
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha)}
}

func (f *liveFacts) holdsUntilHeadMoves(ctx context.Context, repo string, pulls delivery.CommitPulls) bool {
	if pulls.OtherBase {
		return false
	}
	if facts := f.server.branches.RepositoryFacts(f.branchCarry(), repo); facts.Fork || facts.Renamed {
		return false
	}
	if f.eventsArrive == nil {
		arrive, err := delivery.PullRequestEventsArrive(ctx, f.server.deps.Store.Pool)
		if err != nil {
			slog.Warn("dispatch: read whether GitHub's pull request deliveries arrive", "error", err)
			if ctx.Err() != nil {
				return false
			}
		}
		f.eventsArrive = &arrive
	}
	return *f.eventsArrive
}

const recordAnsweredBound = 5 * time.Second

func (f *liveFacts) recordAnswered(ctx, recordOn context.Context, repo, sha string, notBefore time.Time) {
	s := f.server
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = s.clock().WithTimeout(context.WithoutCancel(ctx), recordAnsweredBound)
		defer cancel()
	}
	renamed := s.branches.RepositoryFacts(f.branchCarry(), repo).Renamed
	if err := delivery.RecordCommitPullAnswered(recordOn, s.deps.Store.Pool, repo, sha, notBefore, s.resultsNow(), renamed); err != nil {
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			"repo", repo, "commit", sha, "error", err)
	}
}

func (f *liveFacts) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, readErr := f.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	f.answers.Add(pulls)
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

func (f *liveFacts) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	s := f.server
	stored, unattributed, err = delivery.HeadStoredAt(s.storedHeadsReadOn(ctx, repo, sha), s.deps.Store.Pool, repo, sha, issueKey, f.answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			"repo", repo, "commit", sha, "error", err)
	}
	return stored, unattributed, err
}

type closeCopies struct {
	holds      map[[3]string]delivery.HoldAnswer
	branches   map[[3]string]delivery.BranchAnswer
	defaults   map[string]defaultBranchAnswer
	deploys    map[string]currentDeploysAnswer
	exact      map[[3]string]delivery.BranchAnswer
	containing map[[2]string][]workflowstore.ContainingMerge
	request    *closeRequest
}

type closeMisses struct {
	keys     closeKeySet
	holds    []delivery.CloseHoldQuery
	branches []delivery.CloseBranchQuery
	merged   []delivery.CloseMergedQuery
	defaults []string
	deploys  []string
	exact    [][3]string
	ci       []missedCI
	other    bool
}

type missedCI struct {
	proved     []provedCI
	attributed []delivery.AttributedHead
}

func (m closeMisses) any() bool {
	return m.keys.size() > 0 || len(m.holds) > 0 || len(m.branches) > 0 || len(m.merged) > 0 ||
		len(m.defaults) > 0 || len(m.deploys) > 0 || len(m.exact) > 0 || len(m.ci) > 0 || m.other
}

func (m *closeMisses) add(other closeMisses) {
	m.keys.add(other.keys)
	m.holds = append(m.holds, other.holds...)
	m.branches = append(m.branches, other.branches...)
	m.merged = append(m.merged, other.merged...)
	m.defaults = append(m.defaults, other.defaults...)
	m.deploys = append(m.deploys, other.deploys...)
	m.exact = append(m.exact, other.exact...)
	m.ci = append(m.ci, other.ci...)
	m.other = m.other || other.other
}

type storedFacts struct {
	issue      string
	discovers  bool
	proposed   bool
	now        time.Time
	facts      delivery.CloseFacts
	asked      closeKeySet
	copies     *closeCopies
	server     *server
	q          queryer
	predicates map[delivery.CloseHeadQuery]delivery.CloseHeadFact
	branches   map[delivery.CloseBranchQuery]delivery.CloseBranchFact
	linked     map[string][]delivery.MergedPullRequest
	landings   map[[2]string][]delivery.MergedPullRequest
	merged     map[mergeRow]delivery.MergedPullRequest
	holds      map[[3]string]delivery.CloseHoldFact
	observed   map[delivery.CloseBranchQuery]delivery.BranchAnswer
	misses     closeMisses
}

func newStoredFacts(issue string, facts delivery.CloseFacts, asked closeKeySet, copies *closeCopies, now time.Time) *storedFacts {
	stored := &storedFacts{
		issue: issue, now: now, facts: facts, asked: asked, copies: copies,
		predicates: make(map[delivery.CloseHeadQuery]delivery.CloseHeadFact, len(facts.Predicates)),
		branches:   make(map[delivery.CloseBranchQuery]delivery.CloseBranchFact, len(facts.Branches)),
		linked:     make(map[string][]delivery.MergedPullRequest, len(facts.Linked)),
		landings:   make(map[[2]string][]delivery.MergedPullRequest, len(facts.Landings)),
		merged:     make(map[mergeRow]delivery.MergedPullRequest, len(facts.Merged)),
		holds:      make(map[[3]string]delivery.CloseHoldFact, len(facts.Holds)),
	}
	for _, fact := range facts.Predicates {
		stored.predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(fact.Repo), Commit: fact.Commit}] = fact
	}
	for _, fact := range facts.Branches {
		stored.branches[delivery.CloseBranchQuery{Repo: strings.ToLower(fact.Repo), Branch: fact.Branch, Commit: fact.Commit}] = fact
	}
	for _, entry := range facts.Linked {
		stored.linked[strings.ToLower(entry.Repo)] = entry.Pulls
	}
	for _, entry := range facts.Landings {
		stored.landings[[2]string{strings.ToLower(entry.Repo), entry.Branch}] = entry.Pulls
	}
	for _, pull := range facts.Merged {
		if _, held := stored.merged[mergeRowOf(pull.Repo, pull.Number)]; !held {
			stored.merged[mergeRowOf(pull.Repo, pull.Number)] = pull
		}
	}
	for _, fact := range facts.Holds {
		stored.holds[[3]string{strings.ToLower(fact.Repo), fact.Commit, fact.Merge}] = fact
	}
	return stored
}

func (f *storedFacts) closingIssue(issue string) bool {
	if issue != f.issue {
		f.misses.other = true
		return false
	}
	return true
}

func (f *storedFacts) Discovers() bool {
	return f.discovers
}

func (f *storedFacts) Prepare(context.Context, []displaymodel.CheckBlock) bool {
	return false
}

func (f *storedFacts) KeepFetched(context.Context) {}

func (f *storedFacts) Heads(_ context.Context, issue string) ([]delivery.AttributedHead, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return slices.Clone(f.facts.Heads), nil
}

func (f *storedFacts) NewestHead(context.Context, string) (delivery.NewestHead, bool, error) {
	f.misses.other = true
	return delivery.NewestHead{}, false, errCloseFactMissing
}

func (f *storedFacts) Predicate(_ context.Context, repo, sha, issue string) predicateAnswer {
	if !f.closingIssue(issue) {
		return predicateAnswer{failed: true}
	}
	fact, held := f.predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(repo), Commit: sha}]
	switch {
	case !held:
		f.misses.keys.head(repo, sha)
		return predicateAnswer{failed: true}
	case fact.Unattributed:
		return predicateAnswer{failed: true}
	case fact.Stored:
		return predicateAnswer{learned: true}
	}
	if live, read := f.copies.request.predicateOf(repo, sha); read && !live.failed {
		return predicateAnswer{}
	}
	return predicateAnswer{failed: true}
}

func (f *storedFacts) IssueRepository(_ context.Context, issue string) repositoryAnswer {
	if !f.closingIssue(issue) {
		return repositoryAnswer{}
	}
	scan := repoScan{resolved: f.facts.Repo, tooDeep: f.facts.RepoTooDeep}
	return scan.answer(issue)
}

func (f *storedFacts) OnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha}
	if answer, observed := f.observed[key]; observed {
		return answer
	}
	fact, held := f.branches[key]
	if !held {
		f.misses.keys.branch(repo, branch, sha)
		return delivery.BranchUnknown
	}
	if answer := fact.Answer(f.now); answer != delivery.BranchUnknown {
		return answer
	}
	if learned, held := f.copies.branches[[3]string{strings.ToLower(repo), branch, sha}]; held {
		return learned
	}
	f.misses.branches = append(f.misses.branches, delivery.CloseBranchQuery{Repo: repo, Branch: branch, Commit: sha})
	return delivery.BranchUnknown
}

func (f *storedFacts) ExactOnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := [3]string{repo, branch, sha}
	if answer, held := f.copies.exact[key]; held {
		return answer
	}
	f.misses.exact = append(f.misses.exact, key)
	return delivery.BranchUnknown
}

func (f *storedFacts) PrefetchDefaultBranch(context.Context, displaymodel.CheckBlock, comparison) {}

func (f *storedFacts) Merges(_ context.Context, issue string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return slices.Clone(f.facts.Merges), nil
}

func (f *storedFacts) MergesIn(_ context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return slices.Clone(f.linked[strings.ToLower(repo)]), nil
}

func (f *storedFacts) LinkedRepositories(_ context.Context, issue string) ([]linkedRepository, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	links := make([]linkedRepository, 0, len(f.facts.Linked))
	for _, entry := range f.facts.Linked {
		if len(entry.Pulls) > 0 {
			links = append(links, linkedRepository{repo: entry.Repo})
		}
	}
	return links, nil
}

func (f *storedFacts) Landings(_ context.Context, repo, branch string) ([]delivery.MergedPullRequest, error) {
	pulls, held := f.landings[[2]string{strings.ToLower(repo), branch}]
	if !held {
		f.misses.keys.landing(repo, branch, "")
		return nil, errCloseFactMissing
	}
	return slices.Clone(pulls), nil
}

func (f *storedFacts) MergedPull(_ context.Context, repo string, number int) (refreshedMerge, bool) {
	if !f.asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.misses.keys.merge(repo, number)
		return refreshedMerge{}, false
	}
	pull, found := f.merged[mergeRowOf(repo, number)]
	lacking := !found || pull.BaseRef == noMergedBranch || pull.MergeCommitSHA == "" || pull.MergedAt == nil
	if lacking && !f.proposed && !f.copies.request.refreshedRow(mergeRowOf(repo, number)) {
		f.misses.merged = append(f.misses.merged, delivery.CloseMergedQuery{Repo: repo, Number: number})
	}
	return refreshedMerge{pull: pull, found: found}, false
}

func (f *storedFacts) MergedRow(_ context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	if !f.asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.misses.keys.merge(repo, number)
		return delivery.MergedPullRequest{}, false, errCloseFactMissing
	}
	pull, found := f.merged[mergeRowOf(repo, number)]
	return pull, found, nil
}

func (f *storedFacts) ContainingMerges(ctx context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return childContainingMerges(ctx, f.q, issue, repo)
}

func (f *storedFacts) Uncontained(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error) {
	return delivery.WithoutContainedMerges(ctx, f.q, repo, pulls)
}

func (f *storedFacts) Holds(_ context.Context, repo, commit, merge string) delivery.HoldAnswer {
	key := [3]string{strings.ToLower(repo), commit, merge}
	learned, asked := f.copies.holds[key]
	if asked && learned != delivery.HoldUnknown {
		return learned
	}
	fact, read := f.holds[key]
	if !read {
		f.misses.keys.hold(repo, commit, merge)
		return delivery.HoldUnknown
	}
	if stored, known := fact.Answer(); known || asked {
		return stored
	}
	f.misses.holds = append(f.misses.holds, delivery.CloseHoldQuery{Repo: key[0], Commit: commit, Merge: merge})
	return delivery.HoldUnknown
}

func (f *storedFacts) DefaultBranch(_ context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, held := f.copies.defaults[strings.ToLower(repo)]; held {
		return answer.branch, answer.read
	}
	f.misses.defaults = append(f.misses.defaults, repo)
	return noDefaultBranchNamed, delivery.RepositoryReadFailed
}

func (f *storedFacts) CI(ctx context.Context, issue string, proved []provedCI, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	source := f.server.ciSourceOf(f.q, f.copies.request)
	source.stored = true
	missed := missedCI{proved: slices.Clone(proved), attributed: f.facts.Heads}
	blocks := make([]displaymodel.CheckBlock, len(proved))
	for index, p := range proved {
		blocks[index] = *p.check
		blocks[index].Results = slices.Clone(p.check.Results)
		missed.proved[index].check = &blocks[index]
	}
	answers, err := f.server.answerCI(ctx, source, noCommitNamed, func(ctx context.Context) ([]delivery.AttributedHead, error) {
		return f.Heads(ctx, issue)
	}, issue, proved, gate)
	if source.missed {
		f.misses.ci = append(f.misses.ci, missed)
	}
	return answers, err
}

func (f *storedFacts) Deploys(_ context.Context, repo string) currentDeploysAnswer {
	if answer, held := f.copies.deploys[repo]; held {
		return answer
	}
	f.misses.deploys = append(f.misses.deploys, repo)
	return currentDeploysAnswer{err: errCloseFactMissing}
}
