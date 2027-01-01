package core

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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	IssueRepository(ctx context.Context, issue string) RepositoryAnswer
	OnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer
	ExactOnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer
	PrefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison)
	Merges(ctx context.Context, issue string) ([]delivery.MergedPullRequest, error)
	MergesIn(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, error)
	LinkedRepositories(ctx context.Context, issue string) ([]LinkedRepository, error)
	Landings(ctx context.Context, repo, branch string) ([]delivery.MergedPullRequest, error)
	MergedPull(ctx context.Context, repo string, number int) (learned refreshedMerge, refreshed bool)
	MergedRow(ctx context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error)
	ContainingMerges(ctx context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error)
	Uncontained(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error)
	Holds(ctx context.Context, repo, commit, merge string) holdRead
	DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead)
	CISource(ctx context.Context, proved []provedCI) ciSource
	AnnotateWords(context.Context, *displaymodel.CheckBlock) error
	Deploys(ctx context.Context, repo string) currentDeploysAnswer
}

type predicateAnswer struct {
	learned, failed bool
}

var errCloseFactMissing = errors.New("the close's snapshot holds no answer of a fact its decision reads")

type closeKeySet struct {
	heads      map[delivery.CloseHeadQuery]bool
	branches   map[delivery.CloseBranchQuery]bool
	landings   map[delivery.CloseLandingQuery]bool
	merged     map[delivery.CloseMergedQuery]bool
	holds      map[delivery.CloseHoldQuery]bool
	ciHeads    map[ciHeadKey]bool
	ciRepos    map[string]bool
	ciPulls    map[checkStateOpenPull]bool
	ciAsks     map[ciFallbackAsk]bool
	containing map[[2]string]bool
	deploys    map[string]bool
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

func (k *closeKeySet) ciHead(key ciHeadKey) {
	if k != nil {
		addKey(&k.ciHeads, key)
	}
}

func (k *closeKeySet) ciRepo(repo string) {
	if k != nil {
		addKey(&k.ciRepos, strings.ToLower(repo))
	}
}

func (k *closeKeySet) ciPull(pull checkStateOpenPull) {
	if k != nil {
		addKey(&k.ciPulls, pull)
	}
}

func (k *closeKeySet) ciAsk(ask ciFallbackAsk) {
	if k != nil {
		addKey(&k.ciAsks, ask)
	}
}

func (k *closeKeySet) containingIn(issue, repo string) {
	if k != nil {
		addKey(&k.containing, [2]string{issue, repo})
	}
}

func (k *closeKeySet) deploy(repo string) {
	if k != nil {
		addKey(&k.deploys, repo)
	}
}

func (k closeKeySet) size() int {
	return len(k.heads) + len(k.branches) + len(k.landings) + len(k.merged) + len(k.holds) +
		len(k.ciHeads) + len(k.ciRepos) + len(k.ciPulls) + len(k.ciAsks) + len(k.containing) + len(k.deploys)
}

func addKeys[K comparable](set *map[K]bool, other map[K]bool) {
	for key := range other {
		addKey(set, key)
	}
}

func (k *closeKeySet) add(other closeKeySet) {
	addKeys(&k.heads, other.heads)
	addKeys(&k.branches, other.branches)
	addKeys(&k.landings, other.landings)
	addKeys(&k.merged, other.merged)
	addKeys(&k.holds, other.holds)
	addKeys(&k.ciHeads, other.ciHeads)
	addKeys(&k.ciRepos, other.ciRepos)
	addKeys(&k.ciPulls, other.ciPulls)
	addKeys(&k.ciAsks, other.ciAsks)
	addKeys(&k.containing, other.containing)
	addKeys(&k.deploys, other.deploys)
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
	server            *Server
	reader            *ComparisonReader
	trace             *factTrace
	readOnly          bool
	answers           delivery.HeadAnswers
	askedPulls        map[[2]string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
	Observed          map[delivery.CloseBranchQuery]delivery.BranchAnswer `json:"-" dispatch:"private"`
	branchRows        map[delivery.CloseBranchQuery]bool
	reused            map[[3]string]bool
	holdRows          map[[3]string]delivery.HoldAnswer
	predicates        map[[2]string]predicateAnswer
	unstored          map[[2]string]bool
	fetched           map[[2]string]commitPullRead
	neededHeads       map[mergeRow]bool
	revision          *delivery.IssueRevision
	request           *closeRequest
	gateHeads         *GateOpenHeads
}

func (f *liveFacts) requestOf(ctx context.Context) *closeRequest {
	if f.request == nil {
		f.request = closeRequestOf(ctx)
	}
	return f.request
}

func (f *liveFacts) branchCarry(ctx context.Context) *delivery.BranchCarry {
	if f.readOnly {
		return &f.requestOf(ctx).carried
	}
	return nil
}

func (f *liveFacts) branchWrite() *delivery.BranchWrite {
	if f.readOnly {
		return nil
	}
	return f.server.BranchWrite()
}

func (f *liveFacts) Discovers() bool {
	return f.server.Deps.ResultsGitHubForAPI() != nil
}

func (f *liveFacts) Prepare(ctx context.Context, checks []displaymodel.CheckBlock) bool {
	f.fetched = f.prefetchCommitPulls(ctx, checks)
	f.server.Hooks.afterResultsPrefetch()
	return len(f.fetched) > 0
}

func (f *liveFacts) KeepFetched(ctx context.Context) {
	f.keepFetched(ctx, f.fetched)
}

func (f *liveFacts) Heads(ctx context.Context, issue string) ([]delivery.AttributedHead, error) {
	s := f.server
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, s.Deps.Store.Pool, issue, f.answers, nil, nil)
	if err == nil && f.gateHeads != nil {
		heads, err = f.gateHeads.Heads(ctx, s, issue, heads)
	}
	return heads, err
}

func (f *liveFacts) NewestHead(ctx context.Context, issue string) (delivery.NewestHead, bool, error) {
	return delivery.NewestPullRequestHead(ctx, f.server.Deps.Store.Pool, issue, f.answers)
}

func (f *liveFacts) Predicate(ctx context.Context, repo, sha, issue string) predicateAnswer {
	return keepAnswer(&f.predicates, [2]string{strings.ToLower(repo), sha}, f.predicate(ctx, repo, sha, issue))
}

func openOrMerged(head delivery.PullRequestHead) bool {
	return head.State == "open" || head.State == "merged"
}

func (f *liveFacts) unstore(repo, sha string, pulls delivery.CommitPulls) {
	if slices.ContainsFunc(pulls.Heads, openOrMerged) || f.readOnly && len(pulls.Heads) > 0 {
		keepAnswer(&f.unstored, [2]string{strings.ToLower(repo), sha}, true)
	}
}

func (f *liveFacts) predicate(ctx context.Context, repo, sha, issue string) predicateAnswer {
	s := f.server
	s.Hooks.beforeResultsReadThrough(ctx, repo, sha)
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
	s.Hooks.beforeResultsClaim(ctx, repo, sha)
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

func (f *liveFacts) IssueRepository(ctx context.Context, issue string) RepositoryAnswer {
	return CheckIssueRepository(ctx, f.server.Deps.Store.Pool, issue)
}

func (f *liveFacts) OnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	s := f.server
	request := f.requestOf(ctx)
	key := [3]string{strings.ToLower(repo), branch, sha}
	answer, asked, observed := s.Branches.ApplyCommitOnBranch(
		ctx, f.branchWrite(), s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), f.answers,
		f.branchCarry(ctx), repo, branch, sha, s.ResultsNow(), request.branches[key])
	if asked != nil && ctx.Err() == nil {
		keepAnswer(&request.branches, key, asked)
	}
	if observed.Read {
		if f.Observed == nil {
			f.Observed = map[delivery.CloseBranchQuery]delivery.BranchAnswer{}
		}
		f.Observed[delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}] = observed.Answer
		keepAnswer(&f.branchRows, delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}, observed.Found)
	}
	if observed.Stored {
		f.requestOf(ctx).storedShared = true
	}
	if observed.Reused {
		keepAnswer(&f.reused, key, true)
	}
	return answer
}

func (f *liveFacts) fillOnBranch(ctx context.Context, repo, branch, sha string) (delivery.BranchAnswer, bool) {
	s := f.server
	request := f.requestOf(ctx)
	key := [3]string{strings.ToLower(repo), branch, sha}
	answer, asked, observed := s.Branches.StoreCommitOnBranch(
		ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), f.answers,
		f.branchCarry(ctx), repo, branch, sha, s.ResultsNow(), request.branches[key], f.readOnly)
	if asked != nil && ctx.Err() == nil {
		keepAnswer(&request.branches, key, asked)
	}
	if observed.Stored {
		f.requestOf(ctx).storedShared = true
		query := delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}
		keepAnswer(&f.Observed, query, observed.Answer)
		keepAnswer(&f.branchRows, query, true)
	}
	return answer, observed.Stored
}

func (f *liveFacts) ExactOnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	request, key := f.requestOf(ctx), [3]string{repo, branch, sha}
	if answer, held := request.exact[key]; held {
		return answer
	}
	answer := f.server.exactBranchAnswer(ctx, repo, branch, sha)
	if ctx.Err() == nil {
		keepAnswer(&request.exact, key, answer)
	}
	return answer
}

func (f *liveFacts) PrefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	c := f.reader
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
	carry := f.branchCarry(ctx)
	reads := make([]*delivery.BranchComparison, len(keys))
	fetchSideBySide(ctx, len(keys), func(fetchCtx context.Context, index int) {
		key := keys[index]
		read := s.Branches.PrefetchDefaultBranchCommit(
			fetchCtx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(),
			f.answers, carry, repo, key[1], key[2], s.ResultsNow())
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
	return f.server.Deps.Attributor.MergeOfIssue(ctx, f.server.Deps.Store.Pool, issue, f.answers)
}

func (f *liveFacts) MergesIn(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	return f.server.Deps.Attributor.MergeIn(ctx, f.server.Deps.Store.Pool, issue, repo, f.answers)
}

func (f *liveFacts) LinkedRepositories(ctx context.Context, issue string) ([]LinkedRepository, error) {
	return f.server.LinkedRepositories(ctx, f.server.Deps.Store.Pool, issue)
}

func (f *liveFacts) Landings(ctx context.Context, repo, branch string) ([]delivery.MergedPullRequest, error) {
	return delivery.LandingOf(ctx, f.server.Deps.Store.Pool, repo, branch, f.answers)
}

func (f *liveFacts) MergedPull(ctx context.Context, repo string, number int) (refreshedMerge, bool) {
	s := f.server
	if refresh := f.refreshMerge(ctx, repo, number, false); f.readOnly && refresh.outcome != mergeStored {
		f.answers.Add(refresh.pulls)
	}
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.Deps.Store.Pool, repo, number, f.answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
		return refreshedMerge{}, true
	}
	return refreshedMerge{pull: pull, found: found}, true
}

func (f *liveFacts) fillMergedPull(ctx context.Context, repo string, number int) bool {
	return f.refreshMerge(ctx, repo, number, true).outcome != mergeUnstored
}

func (f *liveFacts) refreshMerge(ctx context.Context, repo string, number int, fill bool) mergeRefresh {
	request := f.requestOf(ctx)
	row := mergeRowOf(repo, number)
	refresh, asked := request.merges[row]
	if asked && refresh.outcome != mergeUnstored {
		return refresh
	}
	if !asked {
		refresh = f.fetchMerge(ctx, repo, number)
	}
	if refresh.outcome == mergeUnstored && fill && f.storesMergeForClose(ctx, row, refresh.pulls) {
		refresh.outcome = mergeStored
	}
	if refresh.outcome == mergeUnstored && (f.readOnly && fill || !f.readOnly && asked) {
		switch stored, err := f.storeFetched(ctx, refresh.pulls); {
		case err != nil:
			slog.Warn("dispatch: store the merged pull request a close request read", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
		case stored:
			refresh.outcome = mergeStored
		}
	}
	if ctx.Err() == nil {
		keepAnswer(&request.merges, row, refresh)
	}
	return refresh
}

func (f *liveFacts) storesMergeForClose(ctx context.Context, row mergeRow, pulls delivery.CommitPulls) bool {
	if f.revision == nil || len(pulls.Heads) != 1 {
		return false
	}
	states, err := f.storedHeadStates(ctx, pulls.Heads)
	if err != nil || states[row].state != "closed" && !movesCreditOf(f.revision.Issue, states[row], pulls.Heads[0]) {
		return false
	}
	accepted, _ := f.applyClosedPull(ctx, f.revision.Issue, pulls, pulls.Heads[0])
	return accepted
}

func (f *liveFacts) fetchMerge(ctx context.Context, repo string, number int) mergeRefresh {
	s := f.server
	if f.readOnly {
		pulls, err := s.Deps.Attributor.ReadPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), &f.requestOf(ctx).messages, repo, number, s.ResultsNow(), f.answers)
		switch {
		case err != nil:
			slog.Warn("dispatch: read a merged pull request a results read orders", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
			return mergeRefresh{outcome: mergeLookupFailed}
		case len(pulls.Heads) == 0 || pulls.Refused():
			return mergeRefresh{outcome: mergeLookupFailed, pulls: pulls}
		}
		return mergeRefresh{outcome: mergeUnstored, pulls: pulls}
	}
	err := s.Deps.Attributor.RefreshPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), s.Deps.Events, &f.requestOf(ctx).messages, repo, number, s.ResultsNow())
	if err != nil {
		slog.Warn("dispatch: refresh a merged pull request a results read orders", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
	}
	var unstored *delivery.UnstoredHead
	switch {
	case errors.As(err, &unstored):
		return mergeRefresh{outcome: mergeUnstored, pulls: unstored.Pulls}
	case err != nil:
		return mergeRefresh{outcome: mergeLookupFailed}
	}
	f.requestOf(ctx).storedShared = true
	return mergeRefresh{outcome: mergeStored}
}

func (f *liveFacts) storeFetched(ctx context.Context, pulls delivery.CommitPulls) (stored bool, err error) {
	s := f.server
	var written int
	if f.readOnly {
		written, err = delivery.StoreHeadEvidence(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls, slices.Sorted(maps.Keys(f.requestOf(ctx).fenced)))
	} else {
		written, err = delivery.StoreAcceptedCommitPulls(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls)
	}
	if written > 0 {
		f.requestOf(ctx).storedShared = true
	}
	return err == nil && written == len(pulls.Heads), err
}

type storedHeadState struct {
	state string
	issue *string
}

func (f *liveFacts) storedHeadStates(ctx context.Context, heads []delivery.PullRequestHead) (map[mergeRow]storedHeadState, error) {
	states := make(map[mergeRow]storedHeadState, len(heads))
	if len(heads) == 0 {
		return states, nil
	}
	repos, numbers := make([]string, len(heads)), make([]int, len(heads))
	for index, head := range heads {
		repos[index], numbers[index] = strings.ToLower(head.Repo), head.Number
	}
	rows, err := f.server.Deps.Store.Pool.Query(ctx, `
		select pull.repo, pull.number, h.state, h.issue_key
		from unnest($1::text[], $2::int[]) pull (repo, number)
		join pull_request_heads h on lower(h.repo) = pull.repo and h.number = pull.number
		where `+delivery.HeadWinsItsSpellings, repos, numbers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var row mergeRow
		var state storedHeadState
		if err := rows.Scan(&row.repo, &row.number, &state.state, &state.issue); err != nil {
			return nil, err
		}
		states[row] = state
	}
	return states, rows.Err()
}

func (f *liveFacts) markRefusedPullsUnread(ctx context.Context, issue string, blockers []CloseBlock) {
	var open []string
	for _, block := range blockers {
		if block.code == apicode.ClosePullRequestOpen {
			open = append(open, block.keys...)
		}
	}
	for _, answer := range f.requestOf(ctx).pulls {
		if answer.err != nil {
			continue
		}
		for _, head := range answer.pulls.Heads {
			if !slices.ContainsFunc(open, func(pull string) bool {
				return strings.EqualFold(pull, fmt.Sprintf("%s#%d", head.Repo, head.Number))
			}) {
				continue
			}
			if err := delivery.LeaveRefusedHeadUnread(ctx, f.server.Deps.Store.Pool, issue, head); err != nil {
				f.server.Log().Warn("dispatch: leave a refused pull request unread",
					append([]any{"issue", issue, "repo", head.Repo, "number", head.Number}, apirefusal.LogFields(err)...)...)
			}
		}
	}
}

func (f *liveFacts) applyClosedPull(ctx context.Context, issue string, pulls delivery.CommitPulls, head delivery.PullRequestHead) (accepted, applied bool) {
	s, request := f.server, f.requestOf(ctx)
	row := mergeRowOf(head.Repo, head.Number)
	if held, attempted := request.applied[row]; attempted {
		return held, false
	}
	head.Expected = f.revision
	pulls.Heads = []delivery.PullRequestHead{head}
	written, err := delivery.StoreCommitPullsForClose(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls)
	if written > 0 {
		f.requestOf(ctx).storedShared = true
	}
	if err == nil && written == 1 {
		err = s.Deps.Store.Pool.QueryRow(ctx, `
			select exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = $2 and `+delivery.HeadWinsItsSpellings+`
					and h.state = $3 and h.head_sha = $4 and h.attribution_complete
					and h.checked_at is not null and h.issue_key is not distinct from $5::text)
		`, head.Repo, head.Number, head.State, head.HeadSHA, head.IssueKey).Scan(&accepted)
	}
	keepAnswer(&request.applied, row, accepted)
	if !accepted {
		s.Log().Warn("dispatch: a close needs a closed pull request whose fetched answer was not stored",
			append([]any{"issue", issue, "repo", head.Repo, "number", head.Number}, apirefusal.LogFields(err)...)...)
		return false, written > 0
	}
	return true, true
}

func movesCreditOf(issue string, stored storedHeadState, head delivery.PullRequestHead) bool {
	return head.AttributionComplete && !StringPointersEqual(stored.issue, head.IssueKey) &&
		(stored.issue != nil && *stored.issue == issue || head.IssueKey != nil && *head.IssueKey == issue)
}

func (f *liveFacts) fillPredicate(ctx context.Context, issue, repo, sha string) (stored, retry bool) {
	pair := [2]string{strings.ToLower(repo), sha}
	if !f.readOnly || !f.unstored[pair] {
		return false, false
	}
	held, answered := f.requestOf(ctx).pullsAt(repo, sha)
	if !answered || held.err != nil {
		return false, false
	}
	states, err := f.storedHeadStates(ctx, held.pulls.Heads)
	if err != nil {
		slog.Warn("dispatch: read the stored states of the pull requests a close's read-only discovery named", append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
		return false, false
	}
	neutral := held.pulls
	neutral.Heads = nil
	var eventful []delivery.PullRequestHead
	for _, head := range held.pulls.Heads {
		row := mergeRowOf(head.Repo, head.Number)
		switch before := states[row]; {
		case !openOrMerged(head):
		case f.neededHeads[row] && (before.state == "closed" || f.revision != nil && movesCreditOf(f.revision.Issue, before, head)):
			eventful = append(eventful, head)
		case before.state != "closed":
			neutral.Heads = append(neutral.Heads, head)
		}
	}
	if len(neutral.Heads)+len(eventful) > 0 {
		claims, claimed := &f.server.CommitPulls, f.server.ResultsNow()
		if !claims.Claim(repo, sha, claimed) {
			return false, false
		}
		defer claims.Release(repo, sha, claimed)
	}
	stored = true
	if len(neutral.Heads) > 0 {
		if stored, err = f.storeFetched(ctx, neutral); err != nil {
			slog.Warn("dispatch: store the pull requests a close's read-only discovery named", append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
		}
	}
	for _, head := range eventful {
		accepted, applied := f.applyClosedPull(ctx, issue, held.pulls, head)
		stored, retry = stored && accepted, retry || applied
	}
	if stored {
		delete(f.unstored, pair)
	}
	return stored, retry
}

func (f *liveFacts) MergedRow(ctx context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	return delivery.MergedPullRequestOf(ctx, f.server.Deps.Store.Pool, repo, number, f.answers)
}

func (f *liveFacts) ContainingMerges(ctx context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error) {
	return childContainingMerges(ctx, f.server.Deps.Store.Pool, issue, repo)
}

func (f *liveFacts) Uncontained(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error) {
	return delivery.WithoutContainedMerges(ctx, f.server.Deps.Store.Pool, repo, pulls)
}

func (f *liveFacts) Holds(ctx context.Context, repo, commit, merge string) holdRead {
	request := f.requestOf(ctx)
	key := [3]string{strings.ToLower(repo), commit, merge}
	s := f.server
	if read, held := request.holds[key]; held {
		if read.answer != delivery.HoldUnknown {
			return read
		}
		stored, err := delivery.StoredCommitHold(ctx, s.Deps.Store.Pool, repo, commit, merge)
		if err != nil {
			slog.Warn("dispatch: read whether a commit holds a merge", append([]any{"repo", repo, "commit", commit, "merge", merge}, apirefusal.LogFields(err)...)...)
		}
		if stored != delivery.HoldUnknown || err != nil {
			return holdRead{answer: stored}
		}
		return read
	}
	answer, stored, before, err := s.Branches.CommitHolds(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), repo, commit, merge, s.ResultsNow(), f.readOnly)
	keepAnswer(&f.holdRows, key, before)
	if stored {
		f.requestOf(ctx).storedShared = true
	}
	return keepAnswer(&request.holds, key, holdRead{answer: answer, noReader: errors.Is(err, githubapp.ErrNoAppKey)})
}

func (f *liveFacts) DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	return f.defaultBranch(ctx, repo, f.branchWrite())
}

func (f *liveFacts) fillDefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	return f.defaultBranch(ctx, repo, nil)
}

func (f *liveFacts) defaultBranch(ctx context.Context, repo string, write *delivery.BranchWrite) (string, delivery.RepositoryRead) {
	s, request, key := f.server, f.requestOf(ctx), strings.ToLower(repo)
	if answer, held := request.defaults[key]; held {
		return answer.branch, answer.read
	}
	var answer defaultBranchAnswer
	if f.readOnly {
		if f.revision != nil {
			mark, err := s.Branches.MarkDefaultBranch(ctx, s.Deps.Store.Pool, repo)
			if err != nil {
				slog.Warn("dispatch: note the default branch that a close begins with", append([]any{"repo", repo}, apirefusal.LogFields(err)...)...)
			}
			keepAnswer(&request.marks, key, mark)
		}
		answer.branch, answer.read = s.Branches.ReadDefaultBranchOf(ctx, s.Deps.ResultsGitHubForAPI(), f.branchCarry(ctx), repo, s.ResultsNow())
	} else {
		answer.branch, answer.read = s.Branches.DefaultBranchOf(ctx, s.Deps.ResultsGitHubForAPI(), write, repo, s.ResultsNow())
	}
	if ctx.Err() == nil {
		keepAnswer(&request.defaults, key, answer)
	}
	return answer.branch, answer.read
}

func (f *liveFacts) CISource(ctx context.Context, _ []provedCI) ciSource {
	return f.liveCI(ctx)
}

func (f *liveFacts) liveCI(ctx context.Context) *liveCISource {
	source := f.server.ciSourceOf(f.server.Deps.Store.Pool, f.requestOf(ctx))
	source.requests = !f.readOnly
	if f.reader != nil {
		source.asked = f.reader.asked
	}
	return source
}

func (f *liveFacts) AnnotateWords(ctx context.Context, check *displaymodel.CheckBlock) error {
	return f.reader.words.Annotate(ctx, f.server.Deps.Store.Pool, check)
}

func (f *liveFacts) readMissedCI(ctx context.Context, issue string, misses []missedCI) bool {
	before := f.requestOf(ctx).ciAnswers()
	for _, miss := range misses {
		if _, err := answerCI(ctx, f.liveCI(ctx), NoCommitNamed, func(context.Context) ([]delivery.AttributedHead, error) {
			return miss.attributed, nil
		}, issue, miss.proved, nil); err != nil {
			slog.Warn("dispatch: read the CI the close's stored view reads", append([]any{"issue", issue}, apirefusal.LogFields(err)...)...)
		}
	}
	return f.requestOf(ctx).ciAnswers() > before
}

func (f *liveFacts) Deploys(ctx context.Context, repo string) currentDeploysAnswer {
	var answer currentDeploysAnswer
	answer.deploys, answer.err = delivery.CurrentDeploys(ctx, f.server.Deps.Store.Pool, repo)
	return answer
}

func fetchSideBySide(ctx context.Context, count int, fetch func(ctx context.Context, index int)) {
	group, groupCtx := duty.NewGroup(ctx, resultsReadConcurrency)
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

const KeepFetchedBound = 30 * time.Second

func (f *liveFacts) keepFetched(ctx context.Context, reads map[[2]string]commitPullRead) {
	if f.readOnly || len(reads) == 0 {
		return
	}
	keeping, cancel := f.server.Clock().WithTimeout(context.WithoutCancel(ctx), KeepFetchedBound)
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
		claimed := f.server.ResultsNow()
		if !f.server.CommitPulls.Claim(pair[0], pair[1], claimed) {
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
	if s.Deps.ResultsGitHubForAPI() == nil {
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
			if s.CommitPulls.Refuses(repo, result.CommitSHA, s.ResultsNow()) || f.answeredElsewhereHolds(ctx, repo, result.CommitSHA) {
				continue
			}
			stored, unattributed, err := delivery.HeadStoredAt(s.Hooks.beforeStoredHeadsRead(ctx, repo, result.CommitSHA),
				s.Deps.Store.Pool, repo, result.CommitSHA, result.CheckIssueKey, f.answers)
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
		read.pulls, read.err = f.readCommitPulls(fetchCtx, read.repo, read.sha, s.ResultsNow())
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
	answered, err := delivery.AnsweredCommitPulls(ctx, f.server.Deps.Store.Pool, slices.Compact(shas), f.server.ResultsNow())
	if err != nil {
		slog.Warn("dispatch: read which result commits' pull requests a read of any process stored", apirefusal.LogFields(err)...)
		return
	}
	f.answeredElsewhere = answered
}

func (f *liveFacts) answeredElsewhereHolds(ctx context.Context, repo, sha string) bool {
	held, answered := f.answeredElsewhere[[2]string{strings.ToLower(repo), sha}]
	if !answered {
		return false
	}
	return !held || !f.server.Branches.RepositoryFacts(f.branchCarry(ctx), repo).Renamed
}

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
}

func (f *liveFacts) discover(ctx context.Context, repo, sha, issue string, read commitPullRead) commitDiscovery {
	if f.answeredElsewhereHolds(ctx, repo, sha) {
		return commitDiscovery{}
	}
	s := f.server
	now := s.ResultsNow()
	if !f.readOnly && s.CommitPulls.Claim(repo, sha, now) {
		s.Hooks.afterResultsClaim(ctx, repo, sha)
		return f.storeClaimed(ctx, nil, repo, sha, issue, now, read)
	}
	switch s.CommitPulls.Held(repo, sha, now) {
	case delivery.CommitPullCompleted:
		if !s.CommitPulls.CompletedSince(repo, sha, now, f.completionMark) {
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
			held.pulls, held.err = f.readCommitPulls(ctx, repo, sha, now)
			request.keepPulls(repo, sha, held)
		}
		read.pulls, read.err = held.pulls, held.err
	}
	return read.pulls, read.err
}

func (f *liveFacts) readCommitPulls(ctx context.Context, repo, sha string, now time.Time) (delivery.CommitPulls, error) {
	s := f.server
	read := s.Deps.Attributor.ReadCommitPullsForWrite
	if f.readOnly {
		read = s.Deps.Attributor.ReadCommitPulls
	}
	return read(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), &f.requestOf(ctx).messages, repo, sha, now)
}

func (f *liveFacts) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
	s := f.server
	claims := &s.CommitPulls
	pulls, readErr := f.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls)
	if written > 0 {
		f.requestOf(ctx).storedShared = true
	}
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	s.Hooks.afterResultsStore(ctx, repo, sha, storeErr)
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
	}
	failed := readErr != nil || unattributedPast(pulls, sha, issue)
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(storeErr)...)...)
		f.answers.Add(pulls)
		f.unstore(repo, sha, pulls)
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
	if facts := f.server.Branches.RepositoryFacts(f.branchCarry(ctx), repo); facts.Fork || facts.Renamed {
		return false
	}
	if f.eventsArrive == nil {
		arrive, err := delivery.PullRequestEventsArrive(ctx, f.server.Deps.Store.Pool)
		if err != nil {
			slog.Warn("dispatch: read whether GitHub's pull request deliveries arrive", apirefusal.LogFields(err)...)
			if ctx.Err() != nil {
				return false
			}
		}
		f.eventsArrive = &arrive
	}
	return *f.eventsArrive
}

const RecordAnsweredBound = 5 * time.Second

func (f *liveFacts) recordAnswered(ctx, recordOn context.Context, repo, sha string, notBefore time.Time) {
	s := f.server
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = s.Clock().WithTimeout(context.WithoutCancel(ctx), RecordAnsweredBound)
		defer cancel()
	}
	renamed := s.Branches.RepositoryFacts(f.branchCarry(ctx), repo).Renamed
	if err := delivery.RecordCommitPullAnswered(recordOn, s.Deps.Store.Pool, repo, sha, notBefore, s.ResultsNow(), renamed); err != nil {
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
}

func (f *liveFacts) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, readErr := f.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	f.answers.Add(pulls)
	f.unstore(repo, sha, pulls)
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
		append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
}

func (f *liveFacts) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	s := f.server
	stored, unattributed, err = delivery.HeadStoredAt(s.Hooks.beforeStoredHeadsRead(ctx, repo, sha), s.Deps.Store.Pool, repo, sha, issueKey, f.answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
	return stored, unattributed, err
}

type closeCopies struct {
	holds      map[[3]string]holdRead
	branches   map[[3]string]delivery.BranchAnswer
	defaults   map[string]defaultBranchAnswer
	deploys    map[string]currentDeploysAnswer
	exact      map[[3]string]delivery.BranchAnswer
	containing map[[2]string][]workflowstore.ContainingMerge
}

type closeMisses struct {
	keys       closeKeySet
	holds      []delivery.CloseHoldQuery
	branches   []delivery.CloseBranchQuery
	merged     []delivery.CloseMergedQuery
	defaults   []string
	exact      [][3]string
	ci         []missedCI
	predicates []delivery.CloseHeadQuery
	other      bool
}

type missedCI struct {
	proved     []provedCI
	attributed []delivery.AttributedHead
}

func (m closeMisses) strict() bool {
	return m.keys.size() > 0 || len(m.holds) > 0 || len(m.branches) > 0 || len(m.merged) > 0 ||
		len(m.defaults) > 0 || len(m.exact) > 0 || len(m.ci) > 0 || m.other
}

func (m closeMisses) any() bool {
	return m.strict() || len(m.predicates) > 0
}

func (m *closeMisses) add(other closeMisses) {
	m.keys.add(other.keys)
	m.holds = append(m.holds, other.holds...)
	m.branches = append(m.branches, other.branches...)
	m.merged = append(m.merged, other.merged...)
	m.defaults = append(m.defaults, other.defaults...)
	m.exact = append(m.exact, other.exact...)
	m.ci = append(m.ci, other.ci...)
	m.predicates = append(m.predicates, other.predicates...)
	m.other = m.other || other.other
}
