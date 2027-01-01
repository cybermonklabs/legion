package checkkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

type checkFacts interface {
	Discovers() bool
	Prepare(ctx context.Context, checks []displaymodel.CheckBlock) bool
	KeepFetched(ctx context.Context)
	Heads(ctx context.Context, issue string) ([]delivery.AttributedHead, error)
	NewestHead(ctx context.Context, issue string) (delivery.NewestHead, bool, error)
	Predicate(ctx context.Context, repo, sha, issue string) PredicateAnswer
	IssueRepository(ctx context.Context, issue string) core.RepositoryAnswer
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
	Holds(ctx context.Context, repo, commit, merge string) core.HoldRead
	DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead)
	CISource(ctx context.Context, proved []provedCI) ciSource
	AnnotateWords(context.Context, *displaymodel.CheckBlock) error
	Deploys(ctx context.Context, repo string) CurrentDeploysAnswer
}

type PredicateAnswer struct {
	learned, failed bool
}

var ErrCloseFactMissing = errors.New("the close's snapshot holds no answer of a fact its decision reads")

const (
	commitPullsFact   = "the pull requests of a commit"
	commitHoldFact    = "whether a commit holds a merge"
	defaultBranchFact = "the default branch of a repository"
	mergedPullFact    = "a merged pull request"
)

var errMergeIncomplete = storedIncompleteError{stored: "merge"}

type storedIncompleteError struct{ stored, earlierRead string }

func (e storedIncompleteError) Error() string {
	return "what Dispatch stores of its " + e.stored + " is incomplete"
}

func (e storedIncompleteError) RefusalLogFields() []any {
	fields := []any{"stored_incomplete", e.stored}
	if e.earlierRead != "" {
		fields = append(fields, "earlier_read", e.earlierRead)
	}
	return fields
}

func init() {
	apirefusal.Forwards((*liveFacts).unread, (*liveFacts).unreadBranch)
}

type CloseKeySet struct {
	heads      map[delivery.CloseHeadQuery]bool
	branches   map[delivery.CloseBranchQuery]bool
	landings   map[delivery.CloseLandingQuery]bool
	merged     map[delivery.CloseMergedQuery]bool
	holds      map[delivery.CloseHoldQuery]bool
	CiHeads    map[ciHeadKey]bool          `json:"-" dispatch:"private"`
	CiRepos    map[string]bool             `json:"-" dispatch:"private"`
	CiPulls    map[checkStateOpenPull]bool `json:"-" dispatch:"private"`
	ciAsks     map[ciFallbackAsk]bool
	Containing map[[2]string]bool `json:"-" dispatch:"private"`
	Deploys    map[string]bool    `json:"-" dispatch:"private"`
}

func AddKey[K comparable](set *map[K]bool, key K) {
	if *set == nil {
		*set = map[K]bool{}
	}
	(*set)[key] = true
}

func (k *CloseKeySet) head(repo, sha string) {
	if k != nil {
		AddKey(&k.heads, delivery.CloseHeadQuery{Repo: strings.ToLower(repo), Commit: sha})
	}
}

func (k *CloseKeySet) branch(repo, branch, sha string) {
	if k != nil {
		AddKey(&k.branches, delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha})
	}
}

func (k *CloseKeySet) landing(repo, branch, merge string) {
	if k != nil {
		AddKey(&k.landings, delivery.CloseLandingQuery{Repo: strings.ToLower(repo), Branch: branch, Merge: merge})
	}
}

func (k *CloseKeySet) merge(repo string, number int) {
	if k != nil {
		AddKey(&k.merged, delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number})
	}
}

func (k *CloseKeySet) hold(repo, commit, merge string) {
	if k != nil {
		AddKey(&k.holds, delivery.CloseHoldQuery{Repo: strings.ToLower(repo), Commit: commit, Merge: merge})
	}
}

func (k *CloseKeySet) ciHead(key ciHeadKey) {
	if k != nil {
		AddKey(&k.CiHeads, key)
	}
}

func (k *CloseKeySet) ciRepo(repo string) {
	if k != nil {
		AddKey(&k.CiRepos, strings.ToLower(repo))
	}
}

func (k *CloseKeySet) ciPull(pull checkStateOpenPull) {
	if k != nil {
		AddKey(&k.CiPulls, pull)
	}
}

func (k *CloseKeySet) ciAsk(ask ciFallbackAsk) {
	if k != nil {
		AddKey(&k.ciAsks, ask)
	}
}

func (k *CloseKeySet) containingIn(issue, repo string) {
	if k != nil {
		AddKey(&k.Containing, [2]string{issue, repo})
	}
}

func (k *CloseKeySet) deploy(repo string) {
	if k != nil {
		AddKey(&k.Deploys, repo)
	}
}

func (k CloseKeySet) Size() int {
	return len(k.heads) + len(k.branches) + len(k.landings) + len(k.merged) + len(k.holds) +
		len(k.CiHeads) + len(k.CiRepos) + len(k.CiPulls) + len(k.ciAsks) + len(k.Containing) + len(k.Deploys)
}

func addKeys[K comparable](set *map[K]bool, other map[K]bool) {
	for key := range other {
		AddKey(set, key)
	}
}

func (k *CloseKeySet) Add(other CloseKeySet) {
	addKeys(&k.heads, other.heads)
	addKeys(&k.branches, other.branches)
	addKeys(&k.landings, other.landings)
	addKeys(&k.merged, other.merged)
	addKeys(&k.holds, other.holds)
	addKeys(&k.CiHeads, other.CiHeads)
	addKeys(&k.CiRepos, other.CiRepos)
	addKeys(&k.CiPulls, other.CiPulls)
	addKeys(&k.ciAsks, other.ciAsks)
	addKeys(&k.Containing, other.Containing)
	addKeys(&k.Deploys, other.Deploys)
}

func (k CloseKeySet) Clone() CloseKeySet {
	var cloned CloseKeySet
	cloned.Add(k)
	return cloned
}

func (k CloseKeySet) queries(edit *delivery.CloseBasisEdit) delivery.CloseFactQueries {
	return delivery.CloseFactQueries{
		Heads:    slices.Collect(maps.Keys(k.heads)),
		Branches: slices.Collect(maps.Keys(k.branches)),
		Landings: slices.Collect(maps.Keys(k.landings)),
		Merged:   slices.Collect(maps.Keys(k.merged)),
		Holds:    slices.Collect(maps.Keys(k.holds)),
		Edit:     edit,
	}
}

type FactTrace struct {
	Blocks []displaymodel.CheckBlock `json:"-" dispatch:"private"`
}

func CloneCheckBlocks(blocks []displaymodel.CheckBlock) []displaymodel.CheckBlock {
	cloned := slices.Clone(blocks)
	for index := range cloned {
		cloned[index].Results = slices.Clone(cloned[index].Results)
	}
	return cloned
}

type liveFacts struct {
	server            *core.Server
	reader            *ComparisonReader
	Trace             *FactTrace `json:"-" dispatch:"private"`
	ReadOnly          bool       `json:"-" dispatch:"private"`
	answers           delivery.HeadAnswers
	askedPulls        map[[2]string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
	Observed          map[delivery.CloseBranchQuery]delivery.BranchAnswer `json:"-" dispatch:"private"`
	branchRows        map[delivery.CloseBranchQuery]bool
	reused            map[[3]string]bool
	holdRows          map[[3]string]delivery.HoldAnswer
	Predicates        map[[2]string]PredicateAnswer `json:"-" dispatch:"private"`
	Unstored          map[[2]string]bool            `json:"-" dispatch:"private"`
	fetched           map[[2]string]commitPullRead
	NeededHeads       map[MergeRow]bool       `json:"-" dispatch:"private"`
	Revision          *delivery.IssueRevision `json:"-" dispatch:"private"`
	request           *closeRequest
	gateHeads         *GateOpenHeads
}

func (f *liveFacts) RequestOf(ctx context.Context) *closeRequest {
	if f.request == nil {
		f.request = CloseRequestOf(ctx)
	}
	return f.request
}

func (f *liveFacts) branchCarry(ctx context.Context) *delivery.BranchCarry {
	if f.ReadOnly {
		return &f.RequestOf(ctx).carried
	}
	return nil
}

func (f *liveFacts) branchWrite() *delivery.BranchWrite {
	if f.ReadOnly {
		return nil
	}
	return Of(f.server).BranchWrite()
}

func (f *liveFacts) Discovers() bool {
	return f.server.Deps.ResultsGitHubForAPI() != nil
}

func (f *liveFacts) Prepare(ctx context.Context, checks []displaymodel.CheckBlock) bool {
	f.fetched = f.prefetchCommitPulls(ctx, checks)
	f.server.Hooks.AfterResultsPrefetch()
	return len(f.fetched) > 0
}

func (f *liveFacts) KeepFetched(ctx context.Context) {
	f.keepFetched(ctx, f.fetched)
}

func (f *liveFacts) unread(ctx context.Context, dependency string, err error, key ...any) {
	if err == nil || ctx.Err() != nil {
		return
	}
	request, fact := f.RequestOf(ctx), fmt.Sprintln(append([]any{dependency}, key...)...)
	if request.unread[fact] {
		return
	}
	KeepAnswer(&request.unread, fact, true)
	fields := append(append([]any{"dependency", dependency}, key...), apirefusal.LogFields(err)...)
	accesslog.Logger(ctx).Warn("dispatch: a results read could not learn a fact its answer rests on", fields...)
}

func (f *liveFacts) Heads(ctx context.Context, issue string) ([]delivery.AttributedHead, error) {
	s := f.server
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, s.Deps.Store.Pool, issue, f.answers, nil, nil)
	if err == nil && f.gateHeads != nil {
		heads, err = f.gateHeads.Heads(ctx, s, issue, heads)
	}
	f.unread(ctx, "the pull request heads of an issue", err, "issue", issue)
	return heads, err
}

func (f *liveFacts) NewestHead(ctx context.Context, issue string) (delivery.NewestHead, bool, error) {
	head, found, err := delivery.NewestPullRequestHead(ctx, f.server.Deps.Store.Pool, issue, f.answers)
	f.unread(ctx, "the newest pull request head of an issue", err, "issue", issue)
	return head, found, err
}

func (f *liveFacts) Predicate(ctx context.Context, repo, sha, issue string) PredicateAnswer {
	return KeepAnswer(&f.Predicates, [2]string{strings.ToLower(repo), sha}, f.predicate(ctx, repo, sha, issue))
}

func openOrMerged(head delivery.PullRequestHead) bool {
	return head.State == "open" || head.State == "merged"
}

func (f *liveFacts) unstore(repo, sha string, pulls delivery.CommitPulls) {
	if slices.ContainsFunc(pulls.Heads, openOrMerged) || f.ReadOnly && len(pulls.Heads) > 0 {
		KeepAnswer(&f.Unstored, [2]string{strings.ToLower(repo), sha}, true)
	}
}

func (f *liveFacts) predicate(ctx context.Context, repo, sha, issue string) PredicateAnswer {
	s := f.server
	s.Hooks.BeforeResultsReadThrough(ctx, repo, sha)
	stored, unattributed, err := f.headStoredAt(ctx, repo, sha, issue)
	switch {
	case err != nil:
		return PredicateAnswer{failed: true}
	case stored && len(unattributed) == 0:
		return PredicateAnswer{learned: true}
	}
	pair := [2]string{repo, sha}
	if failed, asked := f.askedPulls[pair]; asked {
		if !failed {
			_ = f.unattributed(ctx, repo, sha, unattributed)
		}
		return PredicateAnswer{failed: failed || len(unattributed) > 0}
	}
	s.Hooks.BeforeResultsClaim(ctx, repo, sha)
	discovered := f.discover(ctx, repo, sha, issue, f.fetched[pair])
	if discovered.cancelled {
		return PredicateAnswer{}
	}
	f.askedPulls[pair] = discovered.failed
	failed := discovered.failed
	if !failed && (len(unattributed) > 0 || discovered.recheck) {
		_, unattributed, err = f.headStoredAt(ctx, repo, sha, issue)
		_ = f.unattributed(ctx, repo, sha, unattributed)
		failed = err != nil || len(unattributed) > 0
	}
	return PredicateAnswer{learned: discovered.learned || failed, failed: failed}
}

func (f *liveFacts) IssueRepository(ctx context.Context, issue string) core.RepositoryAnswer {
	repo, err := refs.IssueRepository(ctx, f.server.Deps.Store.Pool, issue)
	f.unread(ctx, "the repository of an issue", err, "issue", issue)
	return core.RepositoryAnswer{Repo: repo, Answered: err == nil}
}

func (f *liveFacts) OnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	s := f.server
	request := f.RequestOf(ctx)
	key := [3]string{strings.ToLower(repo), branch, sha}
	answer, asked, observed := s.Branches.ApplyCommitOnBranch(
		ctx, f.branchWrite(), s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), f.answers,
		f.branchCarry(ctx), repo, branch, sha, Of(s).ResultsNow(), request.branches[key])
	if asked != nil && ctx.Err() == nil {
		KeepAnswer(&request.branches, key, asked)
	}
	if observed.Read {
		if f.Observed == nil {
			f.Observed = map[delivery.CloseBranchQuery]delivery.BranchAnswer{}
		}
		f.Observed[delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}] = observed.Answer
		KeepAnswer(&f.branchRows, delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}, observed.Found)
	}
	if observed.Stored {
		f.RequestOf(ctx).storedShared = true
	}
	if observed.Reused {
		KeepAnswer(&f.reused, key, true)
	}
	f.unreadBranch(ctx, answer, observed, key)
	return answer
}

func (f *liveFacts) FillOnBranch(ctx context.Context, repo, branch, sha string) (delivery.BranchAnswer, bool) {
	s := f.server
	request := f.RequestOf(ctx)
	key := [3]string{strings.ToLower(repo), branch, sha}
	answer, asked, observed := s.Branches.StoreCommitOnBranch(
		ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), f.answers,
		f.branchCarry(ctx), repo, branch, sha, Of(s).ResultsNow(), request.branches[key], f.ReadOnly)
	if asked != nil && ctx.Err() == nil {
		KeepAnswer(&request.branches, key, asked)
	}
	if observed.Stored {
		f.RequestOf(ctx).storedShared = true
		query := delivery.CloseBranchQuery{Repo: key[0], Branch: branch, Commit: sha}
		KeepAnswer(&f.Observed, query, observed.Answer)
		KeepAnswer(&f.branchRows, query, true)
	}
	f.unreadBranch(ctx, answer, observed, key)
	return answer, observed.Stored
}

func (f *liveFacts) unreadBranch(ctx context.Context, answer delivery.BranchAnswer, observed delivery.BranchObservation, key [3]string) {
	if answer == delivery.BranchUnknown || answer == delivery.BranchUnseen {
		f.unread(ctx, defaultBranchFact, observed.DefaultBranchErr, "repo", key[0])
		f.unread(ctx, "whether a commit is on a branch", observed.Err, "repo", key[0], "branch", key[1], "commit", key[2])
	}
}

func (f *liveFacts) ExactOnBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	request, key := f.RequestOf(ctx), [3]string{repo, branch, sha}
	if answer, held := request.exact[key]; held {
		return answer
	}
	answer, err := Of(f.server).ExactBranchAnswer(ctx, repo, branch, sha)
	f.unread(ctx, "whether a commit is on the current head of a branch", err, "repo", strings.ToLower(repo), "branch", branch, "commit", sha)
	if ctx.Err() == nil {
		KeepAnswer(&request.exact, key, answer)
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
	if !own.Answered || own.Repo == nil {
		return
	}
	repo := *own.Repo
	basis := compared.bases[0]
	if named := c.defaults[strings.ToLower(repo)]; basis.Repo != "" || named.Read != delivery.RepositoryReadable || named.Branch != basis.Branch {
		return
	}
	request := f.RequestOf(ctx)
	var keys [][3]string
	planned := map[[3]string]bool{}
	for _, result := range check.Results {
		key := [3]string{strings.ToLower(repo), basis.Branch, result.CommitSHA}
		if result.CommitRepo != nil || compared.derivedAt(result) != nil || planned[key] || compared.exactRefs[key] {
			continue
		}
		if _, answered := c.Commits[key]; answered {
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
			f.answers, carry, repo, key[1], key[2], Of(s).ResultsNow())
		if fetchCtx.Err() == nil {
			reads[index] = read
		}
	})
	for index, key := range keys {
		if reads[index] != nil {
			KeepAnswer(&request.branches, key, reads[index])
		}
	}
}

func (f *liveFacts) Merges(ctx context.Context, issue string) ([]delivery.MergedPullRequest, error) {
	pulls, err := f.server.Deps.Attributor.MergeOfIssue(ctx, f.server.Deps.Store.Pool, issue, f.answers)
	f.unread(ctx, "the merged pull requests of an issue", err, "issue", issue)
	return pulls, err
}

func (f *liveFacts) MergesIn(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	pulls, err := f.server.Deps.Attributor.MergeIn(ctx, f.server.Deps.Store.Pool, issue, repo, f.answers)
	f.unread(ctx, "the merged pull requests an issue links in a repository", err, "issue", issue, "repo", strings.ToLower(repo))
	return pulls, err
}

func (f *liveFacts) LinkedRepositories(ctx context.Context, issue string) ([]LinkedRepository, error) {
	links, err := Of(f.server).LinkedRepositories(ctx, f.server.Deps.Store.Pool, issue)
	f.unread(ctx, "the repositories an issue links", err, "issue", issue)
	return links, err
}

func (f *liveFacts) Landings(ctx context.Context, repo, branch string) ([]delivery.MergedPullRequest, error) {
	pulls, err := delivery.LandingOf(ctx, f.server.Deps.Store.Pool, repo, branch, f.answers)
	f.unread(ctx, "the merged pull requests from a branch", err, "repo", strings.ToLower(repo), "branch", branch)
	return pulls, err
}

func (f *liveFacts) MergedPull(ctx context.Context, repo string, number int) (refreshedMerge, bool) {
	s := f.server
	if refresh := f.refreshMerge(ctx, repo, number, false); f.ReadOnly && refresh.outcome != mergeStored {
		f.answers.Add(refresh.pulls)
	}
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.Deps.Store.Pool, repo, number, f.answers)
	f.unread(ctx, mergedPullFact, err, "repo", strings.ToLower(repo), "number", number)
	if err != nil {
		return refreshedMerge{}, true
	}
	return refreshedMerge{pull: pull, found: found}, true
}

func (f *liveFacts) FillMergedPull(ctx context.Context, repo string, number int) bool {
	return f.refreshMerge(ctx, repo, number, true).outcome != mergeUnstored
}

func (f *liveFacts) refreshMerge(ctx context.Context, repo string, number int, fill bool) mergeRefresh {
	request := f.RequestOf(ctx)
	row := MergeRowOf(repo, number)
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
	if refresh.outcome == mergeUnstored && (f.ReadOnly && fill || !f.ReadOnly && asked) {
		switch stored, err := f.storeFetched(ctx, refresh.pulls); {
		case err != nil:
			accesslog.Logger(ctx).Warn("dispatch: store the merged pull request a close request read", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
		case stored:
			refresh.outcome = mergeStored
		}
	}
	if ctx.Err() == nil {
		KeepAnswer(&request.merges, row, refresh)
	}
	return refresh
}

func (f *liveFacts) storesMergeForClose(ctx context.Context, row MergeRow, pulls delivery.CommitPulls) bool {
	if f.Revision == nil || len(pulls.Heads) != 1 {
		return false
	}
	states, err := f.storedHeadStates(ctx, pulls.Heads)
	if err != nil || !f.storesFirst(states[row], pulls.Heads[0]) {
		return false
	}
	accepted, _ := f.storePullForClose(ctx, f.Revision.Issue, pulls, pulls.Heads[0])
	return accepted
}

func (f *liveFacts) fetchMerge(ctx context.Context, repo string, number int) mergeRefresh {
	s := f.server
	if f.ReadOnly {
		pulls, err := s.Deps.Attributor.ReadPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), &f.RequestOf(ctx).messages, repo, number, Of(s).ResultsNow(), f.answers)
		switch {
		case err != nil:
			f.unread(ctx, mergedPullFact, err, "repo", strings.ToLower(repo), "number", number)
			return mergeRefresh{outcome: mergeLookupFailed}
		case len(pulls.Heads) == 0 || pulls.Refused():
			return mergeRefresh{outcome: mergeLookupFailed, pulls: pulls}
		}
		return mergeRefresh{outcome: mergeUnstored, pulls: pulls}
	}
	err := s.Deps.Attributor.RefreshPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), s.Deps.Events, &f.RequestOf(ctx).messages, repo, number, Of(s).ResultsNow())
	var unstored *delivery.UnstoredHead
	switch {
	case errors.As(err, &unstored):
		accesslog.Logger(ctx).Warn("dispatch: store a merged pull request a results read orders", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
		return mergeRefresh{outcome: mergeUnstored, pulls: unstored.Pulls}
	case err != nil:
		f.unread(ctx, mergedPullFact, err, "repo", strings.ToLower(repo), "number", number)
		return mergeRefresh{outcome: mergeLookupFailed}
	}
	f.RequestOf(ctx).storedShared = true
	return mergeRefresh{outcome: mergeStored}
}

func (f *liveFacts) storeFetched(ctx context.Context, pulls delivery.CommitPulls) (stored bool, err error) {
	s := f.server
	var written int
	if f.ReadOnly {
		written, err = delivery.StoreHeadEvidence(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls, slices.Sorted(maps.Keys(f.RequestOf(ctx).fenced)))
	} else {
		written, err = delivery.StoreAcceptedCommitPulls(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls)
	}
	if written > 0 {
		f.RequestOf(ctx).storedShared = true
	}
	return err == nil && written == len(pulls.Heads), err
}

type storedHeadState struct {
	state string
	issue *string
}

func (f *liveFacts) storedHeadStates(ctx context.Context, heads []delivery.PullRequestHead) (map[MergeRow]storedHeadState, error) {
	states := make(map[MergeRow]storedHeadState, len(heads))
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
		var row MergeRow
		var state storedHeadState
		if err := rows.Scan(&row.Repo, &row.Number, &state.state, &state.issue); err != nil {
			return nil, err
		}
		states[row] = state
	}
	return states, rows.Err()
}

func (f *liveFacts) MarkRefusedPullsUnread(ctx context.Context, issue string, blockers []CloseBlock) {
	var open []string
	for _, block := range blockers {
		if block.Code == apicode.ClosePullRequestOpen {
			open = append(open, block.Keys...)
		}
	}
	for _, answer := range f.RequestOf(ctx).Pulls {
		if answer.err != nil {
			continue
		}
		for _, head := range answer.Pulls.Heads {
			if !slices.ContainsFunc(open, func(pull string) bool {
				return strings.EqualFold(pull, fmt.Sprintf("%s#%d", head.Repo, head.Number))
			}) {
				continue
			}
			if err := delivery.LeaveRefusedHeadUnread(ctx, f.server.Deps.Store.Pool, issue, head); err != nil {
				accesslog.Logger(ctx).Warn("dispatch: leave a refused pull request unread", append([]any{"issue", issue, "repo", head.Repo, "number", head.Number}, apirefusal.LogFields(err)...)...)
			}
		}
	}
}

func (f *liveFacts) storePullForClose(ctx context.Context, issue string, pulls delivery.CommitPulls, head delivery.PullRequestHead) (accepted, applied bool) {
	s, request := f.server, f.RequestOf(ctx)
	row := MergeRowOf(head.Repo, head.Number)
	if held, attempted := request.applied[row]; attempted {
		return held, false
	}
	head.Expected = f.Revision
	pulls.Heads = []delivery.PullRequestHead{head}
	written, err := delivery.StoreCommitPullsForClose(ctx, s.Deps.Store.Pool, s.Deps.Events, pulls)
	if written > 0 {
		f.RequestOf(ctx).storedShared = true
	}
	if err == nil && written == 1 {
		err = s.Deps.Store.Pool.QueryRow(ctx, `
			select exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = $2 and `+delivery.HeadWinsItsSpellings+`
					and h.state = $3 and h.head_sha = $4 and h.attribution_complete
					and h.checked_at is not null and h.issue_key is not distinct from $5::text)
		`, head.Repo, head.Number, head.State, head.HeadSHA, head.IssueKey).Scan(&accepted)
	}
	KeepAnswer(&request.applied, row, accepted)
	if !accepted {
		accesslog.Logger(ctx).Warn("dispatch: a close needs a pull request whose fetched answer was not stored",
			append([]any{"issue", issue, "repo", head.Repo, "number", head.Number}, apirefusal.LogFields(err)...)...)
		return false, written > 0
	}
	return true, true
}

func (f *liveFacts) storesFirst(stored storedHeadState, head delivery.PullRequestHead) bool {
	return stored.state == "closed" || f.Revision != nil && movesCreditOf(f.Revision.Issue, stored, head)
}

func movesCreditOf(issue string, stored storedHeadState, head delivery.PullRequestHead) bool {
	return head.AttributionComplete && !core.StringPointersEqual(stored.issue, head.IssueKey) &&
		(stored.issue != nil && *stored.issue == issue || head.IssueKey != nil && *head.IssueKey == issue)
}

func (f *liveFacts) FillPredicate(ctx context.Context, issue, repo, sha string) (stored, retry bool) {
	pair := [2]string{strings.ToLower(repo), sha}
	if !f.ReadOnly || !f.Unstored[pair] {
		return false, false
	}
	held, answered := f.RequestOf(ctx).PullsAt(repo, sha)
	if !answered || held.err != nil {
		return false, false
	}
	states, err := f.storedHeadStates(ctx, held.Pulls.Heads)
	if err != nil {
		accesslog.Logger(ctx).Warn("dispatch: read the stored states of the pull requests a close's read-only discovery named", append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
		return false, false
	}
	neutral := held.Pulls
	neutral.Heads = nil
	var eventful []delivery.PullRequestHead
	for _, head := range held.Pulls.Heads {
		row := MergeRowOf(head.Repo, head.Number)
		switch before := states[row]; {
		case !openOrMerged(head):
		case f.NeededHeads[row] && f.storesFirst(before, head):
			eventful = append(eventful, head)
		case before.state != "closed":
			neutral.Heads = append(neutral.Heads, head)
		}
	}
	if len(neutral.Heads)+len(eventful) > 0 {
		claims, claimed := &f.server.CommitPulls, Of(f.server).ResultsNow()
		if !claims.Claim(repo, sha, claimed) {
			return false, false
		}
		defer claims.Release(repo, sha, claimed)
	}
	stored = true
	if len(neutral.Heads) > 0 {
		if stored, err = f.storeFetched(ctx, neutral); err != nil {
			accesslog.Logger(ctx).Warn("dispatch: store the pull requests a close's read-only discovery named", append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
		}
	}
	for _, head := range eventful {
		accepted, applied := f.storePullForClose(ctx, issue, held.Pulls, head)
		stored, retry = stored && accepted, retry || applied
	}
	if stored {
		delete(f.Unstored, pair)
	}
	return stored, retry
}

func (f *liveFacts) MergedRow(ctx context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	pull, found, err := delivery.MergedPullRequestOf(ctx, f.server.Deps.Store.Pool, repo, number, f.answers)
	f.unread(ctx, mergedPullFact, err, "repo", strings.ToLower(repo), "number", number)
	return pull, found, err
}

func (f *liveFacts) ContainingMerges(ctx context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error) {
	merges, err := ChildContainingMerges(ctx, f.server.Deps.Store.Pool, issue, repo)
	f.unread(ctx, "the merges that contain an issue's work", err, "issue", issue, "repo", strings.ToLower(repo))
	return merges, err
}

func (f *liveFacts) Uncontained(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error) {
	kept, err := delivery.WithoutContainedMerges(ctx, f.server.Deps.Store.Pool, repo, pulls)
	f.unread(ctx, "which merges of a repository contain each other", err, "repo", strings.ToLower(repo))
	return kept, err
}

func (f *liveFacts) Holds(ctx context.Context, repo, commit, merge string) core.HoldRead {
	request := f.RequestOf(ctx)
	key := [3]string{strings.ToLower(repo), commit, merge}
	s := f.server
	if read, held := request.holds[key]; held {
		if read.Answer != delivery.HoldUnknown {
			return read
		}
		stored, err := delivery.StoredCommitHold(ctx, s.Deps.Store.Pool, repo, commit, merge)
		f.unread(ctx, commitHoldFact, err, "repo", key[0], "commit", commit, "merge", merge)
		if stored != delivery.HoldUnknown || err != nil {
			return core.HoldRead{Answer: stored}
		}
		return read
	}
	answer, stored, before, err := s.Branches.CommitHolds(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), repo, commit, merge, Of(s).ResultsNow(), f.ReadOnly)
	f.unread(ctx, commitHoldFact, err, "repo", key[0], "commit", commit, "merge", merge)
	KeepAnswer(&f.holdRows, key, before)
	if stored {
		f.RequestOf(ctx).storedShared = true
	}
	return KeepAnswer(&request.holds, key, core.HoldRead{Answer: answer, NoReader: errors.Is(err, githubapp.ErrNoAppKey)})
}

func (f *liveFacts) DefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	return f.defaultBranch(ctx, repo, f.branchWrite())
}

func (f *liveFacts) FillDefaultBranch(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	return f.defaultBranch(ctx, repo, nil)
}

func (f *liveFacts) defaultBranch(ctx context.Context, repo string, write *delivery.BranchWrite) (string, delivery.RepositoryRead) {
	s, request, key := f.server, f.RequestOf(ctx), strings.ToLower(repo)
	if answer, held := request.defaults[key]; held {
		return answer.Branch, answer.Read
	}
	var answer core.DefaultBranchAnswer
	var err error
	if f.ReadOnly {
		if f.Revision != nil {
			mark, err := s.Branches.MarkDefaultBranch(ctx, s.Deps.Store.Pool, repo)
			if err != nil {
				accesslog.Logger(ctx).Warn("dispatch: note the default branch that a close begins with", append([]any{"repo", repo}, apirefusal.LogFields(err)...)...)
			}
			KeepAnswer(&request.Marks, key, mark)
		}
		answer.Branch, answer.Read, err = s.Branches.ReadDefaultBranchOf(ctx, s.Deps.ResultsGitHubForAPI(), f.branchCarry(ctx), repo, Of(s).ResultsNow())
	} else {
		answer.Branch, answer.Read, err = s.Branches.DefaultBranchOf(ctx, s.Deps.ResultsGitHubForAPI(), write, repo, Of(s).ResultsNow())
	}
	f.unread(ctx, defaultBranchFact, err, "repo", key)
	if ctx.Err() == nil {
		KeepAnswer(&request.defaults, key, answer)
	}
	return answer.Branch, answer.Read
}

func (f *liveFacts) CISource(ctx context.Context, _ []provedCI) ciSource {
	return f.liveCI(ctx)
}

func (f *liveFacts) liveCI(ctx context.Context) *liveCISource {
	source := Of(f.server).ciSourceOf(f.server.Deps.Store.Pool, f.RequestOf(ctx))
	source.facts, source.requests = f, !f.ReadOnly
	if f.reader != nil {
		source.asked = f.reader.Asked
	}
	return source
}

func (f *liveFacts) AnnotateWords(ctx context.Context, check *displaymodel.CheckBlock) error {
	return f.reader.Words.Annotate(ctx, f.server.Deps.Store.Pool, check)
}

func (f *liveFacts) ReadMissedCI(ctx context.Context, issue string, misses []missedCI) bool {
	before := f.RequestOf(ctx).ciAnswers()
	for _, miss := range misses {
		if _, err := answerCI(ctx, f.liveCI(ctx), NoCommitNamed, func(context.Context) ([]delivery.AttributedHead, error) {
			return miss.attributed, nil
		}, issue, miss.proved, nil); err != nil {
			accesslog.Logger(ctx).Warn("dispatch: read the CI the close's stored view reads", append([]any{"issue", issue}, apirefusal.LogFields(err)...)...)
		}
	}
	return f.RequestOf(ctx).ciAnswers() > before
}

func (f *liveFacts) Deploys(ctx context.Context, repo string) CurrentDeploysAnswer {
	var answer CurrentDeploysAnswer
	answer.Deploys, answer.Err = delivery.CurrentDeploys(ctx, f.server.Deps.Store.Pool, repo)
	f.unread(ctx, "the current deploys of a repository", answer.Err, "repo", strings.ToLower(repo))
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
	if f.ReadOnly || len(reads) == 0 {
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
		if err != nil || (stored && len(unattributed) == 0) {
			continue
		}
		claimed := Of(f.server).ResultsNow()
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
			if s.CommitPulls.Refuses(repo, result.CommitSHA, Of(s).ResultsNow()) || f.answeredElsewhereHolds(ctx, repo, result.CommitSHA) {
				continue
			}
			stored, unattributed, err := delivery.HeadStoredAt(s.Hooks.BeforeStoredHeadsRead(ctx, repo, result.CommitSHA),
				s.Deps.Store.Pool, repo, result.CommitSHA, result.CheckIssueKey, f.answers)
			if err == nil && (!stored || len(unattributed) > 0) {
				reads = append(reads, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey, order: len(reads)})
			}
		}
	}
	if len(reads) == 0 {
		return nil
	}
	request := f.RequestOf(ctx)
	var fetch []int
	for index := range reads {
		read := &reads[index]
		if held, answered := request.PullsAt(read.repo, read.sha); answered {
			read.pulls, read.err, read.fetched, read.whole = held.Pulls, held.err, true, true
			continue
		}
		fetch = append(fetch, index)
	}
	fetchSideBySide(ctx, len(fetch), func(fetchCtx context.Context, at int) {
		read := &reads[fetch[at]]
		switch s.CommitPulls.Held(read.repo, read.sha, Of(s).ResultsNow()) {
		case delivery.CommitPullCompleted, delivery.CommitPullFailed:
			return
		}
		read.pulls, read.err = f.readCommitPulls(fetchCtx, read.repo, read.sha, Of(s).ResultsNow())
		read.fetched, read.whole = true, fetchCtx.Err() == nil
	})
	for _, index := range fetch {
		if read := reads[index]; read.whole {
			request.keepPulls(read.repo, read.sha, commitPullsAnswer{Pulls: read.pulls, err: read.err})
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
	answered, err := delivery.AnsweredCommitPulls(ctx, f.server.Deps.Store.Pool, slices.Compact(shas), Of(f.server).ResultsNow())
	if err != nil {
		accesslog.Logger(ctx).Warn("dispatch: read which result commits' pull requests a read of any process stored", apirefusal.LogFields(err)...)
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
	now := Of(s).ResultsNow()
	if !f.ReadOnly && s.CommitPulls.Claim(repo, sha, now) {
		s.Hooks.AfterResultsClaim(ctx, repo, sha)
		return f.storeClaimed(ctx, nil, repo, sha, issue, now, read)
	}
	hold, failure := s.CommitPulls.HeldWithFailure(ctx, repo, sha, now)
	switch hold {
	case delivery.CommitPullCompleted:
		if !s.CommitPulls.CompletedSince(repo, sha, now, f.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		f.unread(ctx, commitPullsFact, failure, "repo", strings.ToLower(repo), "commit", sha)
		return commitDiscovery{failed: true}
	}
	return f.answerAlone(ctx, repo, sha, issue, now, read)
}

func (f *liveFacts) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		request := f.RequestOf(ctx)
		held, answered := request.PullsAt(repo, sha)
		if !answered {
			held.Pulls, held.err = f.readCommitPulls(ctx, repo, sha, now)
			request.keepPulls(repo, sha, held)
		}
		read.pulls, read.err = held.Pulls, held.err
	}
	return read.pulls, read.err
}

func (f *liveFacts) readCommitPulls(ctx context.Context, repo, sha string, now time.Time) (delivery.CommitPulls, error) {
	s := f.server
	read := s.Deps.Attributor.ReadCommitPullsForWrite
	if f.ReadOnly {
		read = s.Deps.Attributor.ReadCommitPulls
	}
	return read(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), &f.RequestOf(ctx).messages, repo, sha, now)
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
		f.RequestOf(ctx).storedShared = true
	}
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	s.Hooks.AfterResultsStore(ctx, repo, sha, storeErr)
	failure := f.discoveryFailure(context.WithoutCancel(ctx), repo, sha, issue, pulls, readErr)
	switch {
	case storeErr != nil:
		accesslog.Logger(ctx).Warn("dispatch: store the pull requests GitHub named for a result's commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(storeErr)...)...)
		f.answers.Add(pulls)
		f.unstore(repo, sha, pulls)
		if failure != nil {
			claims.Fail(ctx, repo, sha, claimed, failure)
			return commitDiscovery{learned: true, failed: true}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha)}
	case failure != nil:
		claims.Fail(ctx, repo, sha, claimed, failure)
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
			accesslog.Logger(ctx).Warn("dispatch: read whether GitHub's pull request deliveries arrive", apirefusal.LogFields(err)...)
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
	if err := delivery.RecordCommitPullAnswered(recordOn, s.Deps.Store.Pool, repo, sha, notBefore, Of(s).ResultsNow(), renamed); err != nil {
		accesslog.Logger(ctx).Warn("dispatch: record for every process that a result commit's pull requests are stored",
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
	if f.discoveryFailure(ctx, repo, sha, issue, pulls, readErr) != nil {
		return commitDiscovery{learned: learned, failed: true}
	}
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha)}
}

func (f *liveFacts) discoveryFailure(ctx context.Context, repo, sha, issue string, pulls delivery.CommitPulls, readErr error) error {
	f.unread(ctx, commitPullsFact, readErr, "repo", strings.ToLower(repo), "commit", sha)
	return errors.Join(readErr, f.unattributed(ctx, repo, sha, unattributedPast(pulls, sha, issue)))
}

func (f *liveFacts) unattributed(ctx context.Context, repo, sha string, heads []delivery.UnattributedHead) error {
	fetched, _ := f.RequestOf(ctx).PullsAt(repo, sha)
	var failures []error
	for _, head := range heads {
		var unread []*delivery.UnreadCommitsError
		for _, own := range fetched.Pulls.Heads {
			if own.UnreadCommits != nil && own.HeadSHA == head.HeadSHA && MergeRowOf(own.Repo, own.Number) == MergeRowOf(head.Repo, head.Number) {
				unread = append(unread, own.UnreadCommits)
			}
		}
		if len(unread) == 0 {
			unread = append(unread, &delivery.UnreadCommitsError{Repo: head.Repo, Number: head.Number, Err: storedIncompleteError{stored: "attribution", earlierRead: head.ReadID}})
		}
		for _, failure := range unread {
			f.unread(ctx, "the attribution of a pull request", failure.Err, "repo", strings.ToLower(failure.Repo), "number", failure.Number, "head", head.HeadSHA)
			failures = append(failures, failure)
		}
	}
	return errors.Join(failures...)
}

func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return openOrMerged(head) && head.HeadSHA == sha && !head.AttributionComplete
	})
}

func unattributedPast(pulls delivery.CommitPulls, sha, issueKey string) []delivery.UnattributedHead {
	var past []delivery.UnattributedHead
	for _, head := range pulls.Heads {
		row := delivery.UnattributedHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA}
		if openOrMerged(head) && head.HeadSHA != sha && !head.AttributionComplete &&
			(head.IssueKey == nil || *head.IssueKey != issueKey) && !slices.Contains(past, row) {
			past = append(past, row)
		}
	}
	return past
}

func (f *liveFacts) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored bool, unattributed []delivery.UnattributedHead, err error) {
	s := f.server
	stored, unattributed, err = delivery.HeadStoredAt(s.Hooks.BeforeStoredHeadsRead(ctx, repo, sha), s.Deps.Store.Pool, repo, sha, issueKey, f.answers)
	f.unread(ctx, "the stored pull request heads of a commit", err, "repo", strings.ToLower(repo), "commit", sha)
	return stored, unattributed, err
}

type closeCopies struct {
	Holds      map[[3]string]core.HoldRead                   `json:"-" dispatch:"private"`
	Branches   map[[3]string]delivery.BranchAnswer           `json:"-" dispatch:"private"`
	Defaults   map[string]core.DefaultBranchAnswer           `json:"-" dispatch:"private"`
	Deploys    map[string]CurrentDeploysAnswer               `json:"-" dispatch:"private"`
	Exact      map[[3]string]delivery.BranchAnswer           `json:"-" dispatch:"private"`
	Containing map[[2]string][]workflowstore.ContainingMerge `json:"-" dispatch:"private"`
}

type CloseMisses struct {
	Keys       CloseKeySet                 `json:"-" dispatch:"private"`
	Holds      []delivery.CloseHoldQuery   `json:"-" dispatch:"private"`
	Branches   []delivery.CloseBranchQuery `json:"-" dispatch:"private"`
	Merged     []delivery.CloseMergedQuery `json:"-" dispatch:"private"`
	Defaults   []string                    `json:"-" dispatch:"private"`
	Exact      [][3]string                 `json:"-" dispatch:"private"`
	Ci         []missedCI                  `json:"-" dispatch:"private"`
	Predicates []delivery.CloseHeadQuery   `json:"-" dispatch:"private"`
	Other      bool                        `json:"-" dispatch:"private"`
}

type missedCI struct {
	proved     []provedCI
	attributed []delivery.AttributedHead
}

func (m CloseMisses) Strict() bool {
	return m.Keys.Size() > 0 || len(m.Holds) > 0 || len(m.Branches) > 0 || len(m.Merged) > 0 ||
		len(m.Defaults) > 0 || len(m.Exact) > 0 || len(m.Ci) > 0 || m.Other
}

func (m CloseMisses) Any() bool {
	return m.Strict() || len(m.Predicates) > 0
}

func (m *CloseMisses) Add(other CloseMisses) {
	m.Keys.Add(other.Keys)
	m.Holds = append(m.Holds, other.Holds...)
	m.Branches = append(m.Branches, other.Branches...)
	m.Merged = append(m.Merged, other.Merged...)
	m.Defaults = append(m.Defaults, other.Defaults...)
	m.Exact = append(m.Exact, other.Exact...)
	m.Ci = append(m.Ci, other.Ci...)
	m.Predicates = append(m.Predicates, other.Predicates...)
	m.Other = m.Other || other.Other
}
