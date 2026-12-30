package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	PrefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison)
	Merges(ctx context.Context, issue string) ([]delivery.MergedPullRequest, error)
	MergesIn(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, error)
	LinkedRepositories(ctx context.Context, issue string) ([]linkedRepository, error)
	Landings(ctx context.Context, repo, branch, merge string) ([]delivery.MergedPullRequest, error)
	MergedPull(ctx context.Context, repo string, number int) (learned refreshedMerge, refreshed bool)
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
	keys   closeKeySet
	ci     map[string][]ciCopy
	stores delivery.HeadAnswers
	blocks []displaymodel.CheckBlock
}

type ciCopy struct {
	heads     []delivery.NewestHead
	pulls     string
	reason    string
	unordered bool
	ci        *model.CheckCI
	results   []displaymodel.CheckResult
	atHead    map[ciHeadKey]*model.CheckCI
}

func (held ciCopy) answers(p provedCI, pulls string) bool {
	return held.reason == p.reason && held.unordered == p.unordered && held.pulls == pulls && slices.Equal(held.heads, p.heads)
}

func ciPullsKey(heads []delivery.NewestHead, attributed []delivery.AttributedHead) string {
	var key strings.Builder
	for _, head := range heads {
		at := ciHeadKeyOf(head.Repo, head.HeadSHA)
		var rows []string
		for _, row := range attributed {
			if ciHeadKeyOf(row.Repo, row.HeadSHA) == at {
				rows = append(rows, fmt.Sprintf("%s#%d:%t", strings.ToLower(row.RowRepo()), row.Number, row.Open))
			}
		}
		slices.Sort(rows)
		fmt.Fprintf(&key, "%s@%s[%s]", at.repo, at.commit, strings.Join(rows, ","))
	}
	return key.String()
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
	branchFetches     map[[3]string]*delivery.BranchComparison
	fetched           map[[2]string]commitPullRead
	wholeReads        []delivery.CIWholeRead
	ciRuns            map[ciHeadKey]ciRunsRead
	gateHeads         *gateOpenHeads
}

func (f *liveFacts) keys() *closeKeySet {
	if f.trace == nil {
		return nil
	}
	return &f.trace.keys
}

func (f *liveFacts) branchCarry() *delivery.BranchCarry {
	if f.readOnly {
		return &f.carried
	}
	return nil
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
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, issue, f.answers, nil)
	if err == nil && f.gateHeads != nil {
		heads, err = f.gateHeads.heads(ctx, s, issue, heads)
	}
	return heads, err
}

func (f *liveFacts) NewestHead(ctx context.Context, issue string) (delivery.NewestHead, bool, error) {
	return delivery.NewestPullRequestHead(ctx, f.server.deps.Store.Pool, issue, f.answers)
}

func (f *liveFacts) Predicate(ctx context.Context, repo, sha, issue string) predicateAnswer {
	f.keys().head(repo, sha)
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
	f.keys().branch(repo, branch, sha)
	s := f.server
	fetched := [3]string{strings.ToLower(repo), branch, sha}
	answer := s.branches.ApplyCommitOnBranch(
		ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), f.answers,
		f.branchCarry(), repo, branch, sha, s.resultsNow(), f.branchFetches[fetched])
	delete(f.branchFetches, fetched)
	return answer
}

func (f *liveFacts) PrefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	c := f.reader
	f.branchFetches = nil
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
	var keys [][3]string
	planned := map[[3]string]bool{}
	for _, result := range check.Results {
		key := [3]string{strings.ToLower(repo), basis.Branch, result.CommitSHA}
		if result.CommitRepo != nil || compared.derivedAt(result) != nil || planned[key] {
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
	s := f.server
	carry := f.branchCarry()
	reads := make([]*delivery.BranchComparison, len(keys))
	fetchSideBySide(ctx, len(keys), func(fetchCtx context.Context, index int) {
		key := keys[index]
		reads[index] = s.branches.PrefetchDefaultBranchCommit(
			fetchCtx, s.deps.Store.Pool, s.deps.resultsGitHub(),
			f.answers, carry, repo, key[1], key[2], s.resultsNow())
	})
	f.branchFetches = make(map[[3]string]*delivery.BranchComparison, len(keys))
	for index, key := range keys {
		if reads[index] != nil {
			f.branchFetches[key] = reads[index]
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

func (f *liveFacts) Landings(ctx context.Context, repo, branch, merge string) ([]delivery.MergedPullRequest, error) {
	f.keys().landing(repo, branch, merge)
	return delivery.LandingOf(ctx, f.server.deps.Store.Pool, repo, branch, f.answers)
}

func (f *liveFacts) MergedPull(ctx context.Context, repo string, number int) (refreshedMerge, bool) {
	f.keys().merge(repo, number)
	s := f.server
	now := s.resultsNow()
	var refreshErr error
	if f.readOnly {
		pulls, err := s.deps.Attributor.ReadPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), &f.messages, repo, number, now, f.answers)
		f.answers.Add(pulls)
		refreshErr = err
		if f.trace != nil {
			if pulls.Stamped() {
				var stampErr error
				pulls, stampErr = delivery.StampPullRequestHead(ctx, s.deps.Store.Pool, repo, number, now, f.trace.stores)
				refreshErr = errors.Join(refreshErr, stampErr)
			}
			f.trace.stores.Add(pulls)
		}
	} else {
		refreshErr = s.deps.Attributor.RefreshPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), s.deps.Events, &f.messages, repo, number, now)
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

func (f *liveFacts) Holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	f.keys().hold(repo, commit, merge)
	s := f.server
	return s.branches.CommitHolds(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), repo, commit, merge, s.resultsNow(), f.readOnly)
}

func (f *liveFacts) DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	s := f.server
	if f.readOnly {
		return s.branches.ReadDefaultBranchOf(ctx, s.deps.resultsGitHub(), &f.carried, repo, s.resultsNow())
	}
	return s.branches.DefaultBranchOf(ctx, s.deps.resultsGitHub(), repo, s.resultsNow())
}

func (f *liveFacts) CI(ctx context.Context, issue string, proved []provedCI, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	if f.trace == nil {
		return f.server.answerCI(ctx, f, func(ctx context.Context) ([]delivery.AttributedHead, error) {
			return f.reader.attributedHeads(ctx, issue)
		}, issue, proved, gate)
	}
	attributed, err := f.reader.attributedHeads(ctx, issue)
	if err != nil {
		return nil, err
	}
	return f.copyCI(ctx, issue, attributed, proved, gate)
}

func (f *liveFacts) copyCI(ctx context.Context, issue string, attributed []delivery.AttributedHead, proved []provedCI, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	asked := make([]ciCopy, len(proved))
	for index, p := range proved {
		asked[index] = ciCopy{heads: slices.Clone(p.heads), pulls: ciPullsKey(p.heads, attributed), reason: p.reason, unordered: p.unordered}
	}
	answers, err := f.server.answerCI(ctx, f, func(context.Context) ([]delivery.AttributedHead, error) {
		return attributed, nil
	}, issue, proved, gate)
	if err != nil {
		return answers, err
	}
	if f.trace.ci == nil {
		f.trace.ci = map[string][]ciCopy{}
	}
	for index, p := range proved {
		held := asked[index]
		held.ci, held.results, held.atHead = p.check.CI, slices.Clone(p.check.Results), answers[p.check.BlockID]
		f.trace.ci[p.check.BlockID] = append(f.trace.ci[p.check.BlockID], held)
	}
	return answers, nil
}

func (f *liveFacts) fillCI(ctx context.Context, issue string, misses []ciMiss) bool {
	before := ciCopyCount(f.trace.ci)
	for _, miss := range misses {
		pulls := ciPullsKey(miss.proved.heads, miss.attributed)
		if slices.ContainsFunc(f.trace.ci[miss.proved.check.BlockID], func(held ciCopy) bool { return held.answers(miss.proved, pulls) }) {
			continue
		}
		if _, err := f.copyCI(ctx, issue, miss.attributed, []provedCI{miss.proved}, nil); err != nil {
			slog.Warn("dispatch: derive the CI of a check over the close's stored view", "issue", issue, "check", miss.proved.check.BlockID, "error", err)
		}
	}
	return ciCopyCount(f.trace.ci) > before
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
	fetchSideBySide(ctx, len(reads), func(fetchCtx context.Context, index int) {
		read := &reads[index]
		read.pulls, read.err = s.deps.Attributor.ReadCommitPulls(
			fetchCtx, s.deps.Store.Pool, s.deps.resultsGitHub(), &f.messages, read.repo, read.sha, s.resultsNow())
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
	hold := s.commitPulls.Held(repo, sha, now)
	switch hold {
	case delivery.CommitPullCompleted:
		if !s.commitPulls.CompletedSince(repo, sha, now, f.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		return commitDiscovery{failed: true}
	}
	return f.answerAlone(ctx, repo, sha, issue, now, read, hold == delivery.CommitPullUnheld)
}

func (f *liveFacts) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		s := f.server
		return s.deps.Attributor.ReadCommitPulls(
			ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), &f.messages, repo, sha, now)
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

func (f *liveFacts) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead, unheld bool) commitDiscovery {
	pulls, readErr := f.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	f.answers.Add(pulls)
	if unheld && f.trace != nil {
		f.trace.stores.Add(pulls)
	}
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
	holds    map[[3]string]delivery.HoldAnswer
	defaults map[string]defaultBranchAnswer
	deploys  map[string]currentDeploysAnswer
	ci       map[string][]ciCopy
}

type closeMisses struct {
	keys     closeKeySet
	holds    []delivery.CloseHoldQuery
	defaults []string
	deploys  []string
	ci       []ciMiss
	other    bool
}

type ciMiss struct {
	proved     provedCI
	attributed []delivery.AttributedHead
}

func (m closeMisses) any() bool {
	return m.keys.size() > 0 || len(m.holds) > 0 || len(m.defaults) > 0 || len(m.deploys) > 0 || len(m.ci) > 0 || m.other
}

func (m *closeMisses) add(other closeMisses) {
	m.keys.add(other.keys)
	m.holds = append(m.holds, other.holds...)
	m.defaults = append(m.defaults, other.defaults...)
	m.deploys = append(m.deploys, other.deploys...)
	m.ci = append(m.ci, other.ci...)
	m.other = m.other || other.other
}

type storedFacts struct {
	issue      string
	discovers  bool
	now        time.Time
	facts      delivery.CloseFacts
	asked      closeKeySet
	copies     *closeCopies
	learned    delivery.HeadAnswers
	carry      *delivery.BranchCarry
	predicates map[delivery.CloseHeadQuery]delivery.CloseHeadFact
	branches   map[delivery.CloseBranchQuery]delivery.CloseBranchFact
	linked     map[string][]delivery.MergedPullRequest
	landings   map[[2]string][]delivery.MergedPullRequest
	merged     map[mergeRow]delivery.MergedPullRequest
	holds      map[[3]string]delivery.CloseHoldFact
	wanted     closeKeySet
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
		return nil, nil
	}
	return slices.Clone(f.facts.Heads), nil
}

func (f *storedFacts) NewestHead(context.Context, string) (delivery.NewestHead, bool, error) {
	f.misses.other = true
	return delivery.NewestHead{}, false, nil
}

func (f *storedFacts) Predicate(_ context.Context, repo, sha, issue string) predicateAnswer {
	f.wanted.head(repo, sha)
	if !f.closingIssue(issue) {
		return predicateAnswer{}
	}
	fact, held := f.predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(repo), Commit: sha}]
	switch {
	case !held:
		f.misses.keys.head(repo, sha)
		return predicateAnswer{}
	case fact.Unattributed:
		return predicateAnswer{failed: true}
	case fact.Stored:
		return predicateAnswer{learned: true}
	}
	return predicateAnswer{}
}

func (f *storedFacts) IssueRepository(_ context.Context, issue string) repositoryAnswer {
	if !f.closingIssue(issue) {
		return repositoryAnswer{}
	}
	scan := repoScan{resolved: f.facts.Repo, tooDeep: f.facts.RepoTooDeep}
	return scan.answer(issue)
}

func (f *storedFacts) OnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	f.wanted.branch(repo, branch, sha)
	if f.learned.MergedOnBranch(repo, branch, sha) {
		return delivery.BranchCarries
	}
	fact, held := f.branches[delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha}]
	if held {
		if answer := fact.Answer(f.now); answer != delivery.BranchUnknown {
			return answer
		}
	}
	if f.carry != nil {
		if answer, asked := f.carry.Asked(repo, branch, sha); asked {
			return answer
		}
	}
	if !held {
		f.misses.keys.branch(repo, branch, sha)
	}
	return delivery.BranchUnknown
}

func (f *storedFacts) PrefetchDefaultBranch(context.Context, displaymodel.CheckBlock, comparison) {}

func (f *storedFacts) Merges(_ context.Context, issue string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, nil
	}
	return slices.Clone(f.facts.Merges), nil
}

func (f *storedFacts) MergesIn(_ context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, nil
	}
	return slices.Clone(f.linked[strings.ToLower(repo)]), nil
}

func (f *storedFacts) LinkedRepositories(_ context.Context, issue string) ([]linkedRepository, error) {
	if !f.closingIssue(issue) {
		return nil, nil
	}
	links := make([]linkedRepository, 0, len(f.facts.Linked))
	for _, entry := range f.facts.Linked {
		if len(entry.Pulls) > 0 {
			links = append(links, linkedRepository{repo: entry.Repo})
		}
	}
	return links, nil
}

func (f *storedFacts) Landings(_ context.Context, repo, branch, merge string) ([]delivery.MergedPullRequest, error) {
	f.wanted.landing(repo, branch, merge)
	pulls, held := f.landings[[2]string{strings.ToLower(repo), branch}]
	if !held {
		f.misses.keys.landing(repo, branch, merge)
		return nil, nil
	}
	return slices.Clone(pulls), nil
}

func (f *storedFacts) MergedPull(_ context.Context, repo string, number int) (refreshedMerge, bool) {
	f.wanted.merge(repo, number)
	if !f.asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.misses.keys.merge(repo, number)
		return refreshedMerge{}, false
	}
	pull, found := f.merged[mergeRowOf(repo, number)]
	return refreshedMerge{pull: pull, found: found}, false
}

func (f *storedFacts) Holds(_ context.Context, repo, commit, merge string) delivery.HoldAnswer {
	f.wanted.hold(repo, commit, merge)
	key := [3]string{strings.ToLower(repo), commit, merge}
	if answer, held := f.copies.holds[key]; held {
		return answer
	}
	query := delivery.CloseHoldQuery{Repo: key[0], Commit: commit, Merge: merge}
	if fact, read := f.holds[key]; read {
		if answer, stored := fact.Answer(); stored {
			return answer
		}
		f.misses.holds = append(f.misses.holds, query)
		return delivery.HoldUnknown
	}
	f.misses.keys.hold(repo, commit, merge)
	return delivery.HoldUnknown
}

func (f *storedFacts) DefaultBranch(_ context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, held := f.copies.defaults[strings.ToLower(repo)]; held {
		return answer.branch, answer.read
	}
	f.misses.defaults = append(f.misses.defaults, repo)
	return noDefaultBranchNamed, delivery.RepositoryReadFailed
}

func (f *storedFacts) CI(_ context.Context, _ string, proved []provedCI, _ *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	answers := make(map[string]map[ciHeadKey]*model.CheckCI, len(proved))
	for index := range proved {
		p := &proved[index]
		copies := f.copies.ci[p.check.BlockID]
		pulls := ciPullsKey(p.heads, f.facts.Heads)
		at := slices.IndexFunc(copies, func(held ciCopy) bool { return held.answers(*p, pulls) })
		if at < 0 {
			missed := *p
			block := cloneCheckBlocks([]displaymodel.CheckBlock{*p.check})[0]
			missed.check = &block
			f.misses.ci = append(f.misses.ci, ciMiss{proved: missed, attributed: f.facts.Heads})
			continue
		}
		held := copies[at]
		p.check.CI = nil
		if held.ci != nil {
			ci := *held.ci
			p.check.CI = &ci
		}
		p.check.Results = slices.Clone(held.results)
		answers[p.check.BlockID] = held.atHead
	}
	return answers, nil
}

func (f *storedFacts) Deploys(_ context.Context, repo string) currentDeploysAnswer {
	if answer, held := f.copies.deploys[repo]; held {
		return answer
	}
	f.misses.deploys = append(f.misses.deploys, repo)
	return currentDeploysAnswer{err: errCloseFactMissing}
}
