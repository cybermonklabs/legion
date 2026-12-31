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

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *Server) ResultsNow() time.Time {
	if s.ResultsClock != nil {
		return s.ResultsClock()
	}
	return time.Now()
}

// branchWrite is what a writer's results read records a repository's default branch and GitHub id
// through. The server holds the pool and the broker for the process; its Branches cache holds
// neither.
func (s *Server) BranchWrite() *delivery.BranchWrite {
	if s.Deps.Store == nil {
		return nil
	}
	return &delivery.BranchWrite{Pool: s.Deps.Store.Pool, Broker: s.Deps.Events}
}

type gitHubFacts struct {
	defaults       map[string]defaultBranchAnswer
	holdAnswers    map[[3]string]holdRead
	commits        map[[3]string]comparedBranchCommit
	exactCommits   map[[3]string]delivery.BranchAnswer
	exactConfirmed map[[3]string]bool
	ciRuns         map[string]ciHeadRead
	fills          mergeTimeFills
	answers        delivery.HeadAnswers
	carried        delivery.BranchCarry
	askedPulls     map[[2]string]bool
	messages       delivery.CommitMessageReads
}

func newGitHubFacts() *gitHubFacts {
	facts := &gitHubFacts{
		defaults:       map[string]defaultBranchAnswer{},
		holdAnswers:    map[[3]string]holdRead{},
		commits:        map[[3]string]comparedBranchCommit{},
		exactCommits:   map[[3]string]delivery.BranchAnswer{},
		exactConfirmed: map[[3]string]bool{},
		ciRuns:         map[string]ciHeadRead{},
		askedPulls:     map[[2]string]bool{},
	}
	facts.fills.answers, facts.fills.messages = &facts.answers, &facts.messages
	return facts
}

type gitHubFactsKey struct{}

func WithGitHubFacts(ctx context.Context, facts *gitHubFacts) context.Context {
	return context.WithValue(ctx, gitHubFactsKey{}, facts)
}

// IssueGitHubFacts holds GitHub's answers to the check reads of each issue that one write closes. An
// issue keeps its answers when a schema install repeats the write, so GitHub is asked nothing twice
// for it. It takes none of another issue's, and a second read of it within one run of the write drops
// its own: GitHub can answer otherwise by then.
type IssueGitHubFacts map[string]*gitHubFacts

// Under gives the check reads of issue under ctx that issue's answers.
func (f IssueGitHubFacts) Under(ctx context.Context, issue string) context.Context {
	facts, held := f[issue]
	if !held {
		facts = newGitHubFacts()
		f[issue] = facts
	}
	return WithGitHubFacts(ctx, facts)
}

type ComparisonReader struct {
	*gitHubFacts
	usedDefaults      map[string]defaultBranchAnswer
	usedCommits       map[[3]string]comparedBranchCommit
	server            *Server
	words             CheckWordsMemo
	readOnly          bool
	at                string
	repos             map[string]RepositoryAnswer
	bases             map[comparisonKey]comparison
	issueHeads        map[string][]delivery.AttributedHead
	docs              map[string]checkapply.Doc
	applying          map[applyKey][]string
	gateHeads         *GateOpenHeads
	headGeneration    uint64
	linkedBases       map[[3]string]comparison
	linkedMerges      map[string]linkedMergesAnswer
	mergeSets         map[[2]string]mergeSet
	afterMerges       map[[2]string]afterMergeSelection
	containingMerges  map[[2]string][]workflowstore.ContainingMerge
	landingSets       map[[2]string]mergeSet
	merges            map[[3]string]mergeAnswer
	readThroughs      map[[3]string]struct{}
	branchFetches     map[[3]string]*delivery.BranchComparison
	headCI            map[string]map[ciHeadKey]*model.CheckCI
	ciFallbackRepos   map[string]map[ciHeadKey][]string
	wholeReads        []delivery.CIWholeRead
	deploys           map[string]currentDeploysAnswer
	spellings         map[string]string
	failedDiscoveries map[string]map[string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
}

type applyKey struct {
	issue, repo, headRepo, branch, headBranch string
}

type comparisonKey struct {
	issue, when, branches, repo string
}

const NoCommitNamed = ""

type comparison struct {
	bases       []model.CheckBasis
	branchMerge mergeAnswer
	linked      []model.CheckBasis
	reason      string
	unread      string
	mergeUnread string
	subjects    []headSubject
	// mainListings is, for a check scoped to a repository, the listings main made where this read's
	// subjects differ from main's (mainScopedListings); nil elsewhere.
	mainListings ciListings
	unordered    bool
	headReadErr  error
	ci           map[ciHeadKey]*model.CheckCI
	live         bool
	program      string
	deploy       *displaymodel.CheckDeploy
	exactRefs    map[[3]string]bool
	deployHolds  model.ResultCommitStands
	deployReason string

	ciFallbackRepos map[ciHeadKey][]string

	// namedKey is, in the gate's read for a parent's pull request at its head (namedBasis), the CI
	// key of that head; nil elsewhere.
	namedKey *ciHeadKey
}

func (c comparison) served() []model.CheckBasis {
	if len(c.linked) == 0 {
		return c.bases
	}
	return slices.Concat(c.bases, c.linked)
}

func (c comparison) namedCommit() (model.CheckBasis, bool) {
	if len(c.bases) == 1 && c.bases[0].Kind == model.CheckBasisNamed {
		return c.bases[0], true
	}
	return model.CheckBasis{}, false
}

// namedCI is, in the gate's read for a parent's pull request at its head (namedKey), that head's
// CI; nil elsewhere.
func (c comparison) namedCI() *model.CheckCI {
	if c.namedKey == nil {
		return nil
	}
	return c.ci[*c.namedKey]
}

// namedBasis is the basis of a read at a named commit. In the gate's read for a parent's pull
// request whose head is another repository's commit (a fork's) at that commit, it names both the
// pull request's repository and its head's, as that head's own basis does (headBasis), and the CI
// key of that head; a result stands there by the rule the results route applies to that basis
// (namedBasisHolds), and only that head's CI decides (namedCommitStands). Elsewhere it names
// neither, and any result at the commit stands. A failed read of the issue's heads is its error:
// the gate cannot tell which head it reads, so it reads no basis that names no repository in its
// place.
func (c *ComparisonReader) namedBasis(ctx context.Context, issueKey string) (model.CheckBasis, *ciHeadKey, error) {
	basis := model.CheckBasis{Kind: model.CheckBasisNamed, Commit: c.at}
	if c.gateHeads == nil {
		return basis, nil, nil
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	err = c.server.Hooks.afterNamedBasisHeadsRead(err)
	if err != nil {
		return basis, nil, err
	}
	if head, held := c.gateHead(heads); held {
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		basis.Repo, basis.HeadRepo = cmp.Or(head.LinkedRepo, head.Repo), head.HeadRepo
		return basis, &key, nil
	}
	return basis, nil, nil
}

// gateHead is, among heads, the gate's pull request (gateHeads) at the named commit where its head
// is another repository's commit (a fork's): the head namedBasis names, and false where none is.
func (c *ComparisonReader) gateHead(heads []delivery.AttributedHead) (delivery.AttributedHead, bool) {
	g := c.gateHeads
	for _, head := range heads {
		if head.Number == g.Number && strings.EqualFold(head.Repo, g.Repo) && head.HeadSHA == c.at &&
			!strings.EqualFold(head.CommitRepo(), head.Repo) {
			return head, true
		}
	}
	return delivery.AttributedHead{}, false
}

// namedLinkedRecorded is, in the gate's read for a parent's pull request at its head (namedBasis),
// whether result is recorded at that pull request under the issue's link to it, as the results
// writer names it there (LinkedParentHeadRecorded). A failed read of the issue's heads names no such
// pull request; namedBasis has answered that read already.
func (c *ComparisonReader) namedLinkedRecorded(ctx context.Context, issueKey string, result displaymodel.CheckResult) bool {
	if c.gateHeads == nil {
		return false
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		return false
	}
	head, held := c.gateHead(heads)
	return held && LinkedParentHeadRecorded(head, result)
}

// namedBasisHolds is whether result, recorded at the commit of basis, a named basis of a parent's
// pull request (namedBasis), stands there: where the issue resolves to a repository, by the rule
// resultBasisAt applies to the head's commit repository. The issue's implicit repository also
// stands at its own pull request's gate. Where the issue resolves to none, either repository of
// the basis stands.
// answered is false where the read of the issue's repository failed, which leaves the result's
// own repository unknown.
func (c *ComparisonReader) namedBasisHolds(ctx context.Context, issueKey string, basis model.CheckBasis, result displaymodel.CheckResult) (holds, answered bool) {
	own, answered := c.RepositoryOf(ctx, issueKey)
	if !answered {
		return false, false
	}
	if own == nil {
		repo := basis.Repo
		if result.CommitRepo != nil {
			repo = cmp.Or(*result.CommitRepo, repo)
		}
		return refs.NamesEither(basis.Repo, basis.HeadRepo, repo), true
	}
	if result.CommitRepo == nil && strings.EqualFold(*own, basis.Repo) {
		return true, true
	}
	repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
	return strings.EqualFold(c.commitRepositoryName(ctx, issueKey, &basis.HeadRepo), repo), true
}

// derivedForScope is whether result, a result Dispatch derived from CI (CiResultIDPrefix) or a
// CI-absent result Dispatch wrote after it verified the job's absence in the CI record the check
// reads (resultCIRecords), is at a head a basis compared names under both scope and the result's
// repository (repo): a parent's pull request whose head is the fork's commit, whose CI record the
// check's ci_repo chose (SelectCIRecords). Under a ci_repo of the parent, only that CI, or the fallback
// its absence allows, stands at the head; a recorded result does not, since the head is named by its
// commit repository, unless the results writer recorded it under the issue's link to that pull
// request (LinkedParentHeadRecorded). Whether the fallback counts is the CI's to say (subjectState's
// allowFallback).
func derivedForScope(compared comparison, result displaymodel.CheckResult, repo, scope string) bool {
	if !strings.HasPrefix(result.ID, CiResultIDPrefix) && !result.CIAbsent {
		return false
	}
	return slices.ContainsFunc(compared.bases, func(basis model.CheckBasis) bool {
		return (basis.Kind == model.CheckBasisPullRequest || basis.Kind == model.CheckBasisNamed) && basis.HeadRepo != "" &&
			basis.Commit == result.CommitSHA && refs.NamesEither(basis.Repo, basis.HeadRepo, scope) &&
			refs.NamesEither(basis.Repo, basis.HeadRepo, repo)
	})
}

// derivedAtNamedHead lets a CI result or CI-absent result use a named commit as its basis when
// an applicable parent pull request supplies the CI record. The merge gate has its own basis.
func (c *ComparisonReader) derivedAtNamedHead(ctx context.Context, issueKey string, compared comparison, result displaymodel.CheckResult, repo, scope string) bool {
	derived := strings.HasPrefix(result.ID, CiResultIDPrefix)
	if !derived && !result.CIAbsent {
		return false
	}
	named, ok := compared.namedCommit()
	if !ok || c.gateHeads != nil || named.HeadRepo != "" || named.Commit != result.CommitSHA {
		return false
	}
	if _, admitted := compared.ci[ciHeadKeyOf(repo, named.Commit)]; admitted {
		return true
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool {
		return head.HeadSHA == named.Commit && head.Names(scope) && head.Names(repo)
	})
}

// headSubject is one pull request row a check is decided at: its basis, the repository of its
// head's commit (repo), and listing, the repository main lists the row's GitHub check runs in, the
// row's ordinary CI repository (ciOrdinaryRepo); "" where the subject names no row. outsideMain is
// whether main did not hold the row (AttributedHead.OutsideMain): it lists nothing (ciHeadsOf).
type headSubject struct {
	basis       model.CheckBasis
	repo        string
	listing     string
	outsideMain bool
}

func noBases(reason string) comparison {
	return comparison{bases: []model.CheckBasis{}, reason: reason}
}

type RepositoryAnswer struct {
	Repo     *string `json:"-" dispatch:"private"`
	answered bool
}

type defaultBranchAnswer struct {
	branch string
	read   delivery.RepositoryRead
}

type comparedBranchCommit struct {
	answer delivery.BranchAnswer
	stored delivery.StoredBranchObservation
}

func NewComparisonReader(s *Server, at string, readOnly bool, repos map[string]RepositoryAnswer) *ComparisonReader {
	reader := &ComparisonReader{
		gitHubFacts:  newGitHubFacts(),
		usedDefaults: map[string]defaultBranchAnswer{},
		usedCommits:  map[[3]string]comparedBranchCommit{},
		server:       s, readOnly: readOnly,
		at: at, repos: repos,
		bases:          map[comparisonKey]comparison{},
		issueHeads:     map[string][]delivery.AttributedHead{},
		docs:           map[string]checkapply.Doc{},
		applying:       map[applyKey][]string{},
		linkedBases:    map[[3]string]comparison{},
		linkedMerges:   map[string]linkedMergesAnswer{},
		mergeSets:      map[[2]string]mergeSet{},
		afterMerges:    map[[2]string]afterMergeSelection{},
		landingSets:    map[[2]string]mergeSet{},
		merges:         map[[3]string]mergeAnswer{},
		readThroughs:   map[[3]string]struct{}{},
		spellings:      map[string]string{},
		completionMark: s.CommitPulls.Completions(),
	}
	reader.fills.readOnly = readOnly
	return reader
}

func (c *ComparisonReader) shareGitHubFacts(ctx context.Context) {
	if facts, held := ctx.Value(gitHubFactsKey{}).(*gitHubFacts); held {
		facts.fills.readOnly = c.readOnly
		c.gitHubFacts = facts
	}
}

const noMergedBranch = ""

const noDefaultBranchNamed = ""

func (c *ComparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) (comparison, error) {
	if repo, answered := c.RepositoryOf(ctx, check.IssueKey); answered && repo != nil {
		check.Repo = *repo
	}
	compared := c.comparedWith(ctx, *check)
	compared.ci = c.headCI[check.BlockID]
	compared.ciFallbackRepos = c.ciFallbackRepos[check.BlockID]
	check.ComparedWith = compared.served()
	check.ComparedNothing = compared.reason
	compared.exactRefs = c.supersessionBranchCommits(ctx, *check, compared.live)
	c.prefetchDefaultBranch(ctx, *check, compared)
	if err := c.words.Annotate(ctx, c.server.Deps.Store.Pool, check); err != nil {
		return comparison{}, err
	}
	for index := range check.Results {
		result := &check.Results[index]
		stands := c.commitStands(ctx, *check, compared, *result)
		result.CommitStands = &stands
	}
	markNotCounted(check, compared)
	check.PassStands = passStandsOf(*check, compared)
	check.CIUnread = ciUnread(*check, compared)
	return compared, nil
}

func (c *ComparisonReader) prefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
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

func (c *ComparisonReader) comparedWith(ctx context.Context, check displaymodel.CheckBlock) comparison {
	if c.at != NoCommitNamed {
		basis, key, err := c.namedBasis(ctx, check.IssueKey)
		return comparison{bases: []model.CheckBasis{basis}, namedKey: key, headReadErr: err}
	}
	scope := ciRepoScope(check)
	key := comparisonKeyFor(check, scope)
	for {
		if c.headGeneration != c.fills.generation {
			c.clearHeadComparisons()
		}
		generation := c.fills.generation
		compared, held := c.bases[key]
		if !held {
			if check.When == docs.CheckWhenBeforeMerge {
				compared = c.headBases(ctx, check, scope)
			} else {
				compared = c.branchBases(ctx, check)
			}
		}
		answer := c.withLiveDeploy(ctx, check, compared)
		if generation != c.fills.generation {
			continue
		}
		c.bases[key] = compared
		return answer
	}
}

func (c *ComparisonReader) clearHeadComparisons() {
	clear(c.bases)
	clear(c.issueHeads)
	clear(c.linkedBases)
	clear(c.linkedMerges)
	clear(c.mergeSets)
	clear(c.afterMerges)
	clear(c.landingSets)
	clear(c.merges)
	c.headGeneration = c.fills.generation
}

func (c *ComparisonReader) branchBases(ctx context.Context, check displaymodel.CheckBlock) comparison {
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return noBases(c.nothingReason(ctx, check.IssueKey))
	}
	if scope := ciRepoScope(check); scope != "" {
		if _, _, err := refs.SplitGitHubRepo(scope); err != nil {
			return noBases(model.ReasonNoPullRequestOrBranch)
		}
		if !strings.EqualFold(scope, *repo) {
			return c.linkedBranchBases(ctx, check, scope)
		}
		return c.repositoryBranchBases(ctx, check, *repo, false)
	}
	if check.When == CheckWhenAfterMerge {
		return c.afterMergeBases(ctx, check, *repo)
	}
	own := c.mergesIn(ctx, check.IssueKey, *repo, false)
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed)
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, "")
	compared := c.branchesIn(ctx, check, *repo, false, merged)
	if len(compared.bases) == 0 {
		compared = noBases(c.nothingReason(ctx, check.IssueKey))
	} else {
		for _, repo := range linked.repos {
			compared.linked = append(compared.linked, c.linkedBranchBases(ctx, check, repo).bases...)
		}
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

func (c *ComparisonReader) afterMergeBases(ctx context.Context, check displaymodel.CheckBlock, repo string) comparison {
	own := c.afterMergeIn(ctx, check.IssueKey, repo, false)
	if own.failed {
		return noBases(own.unread)
	}
	compared := own.comparison()
	known, unread := own.merge.state == mergeHeld, own.unread
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	for _, name := range linked.repos {
		branch := c.linkedBranchBases(ctx, check, name)
		known = known || branch.branchMerge.state == mergeHeld
		compared.linked = append(compared.linked, branch.bases...)
		if branch.reason == model.ReasonReadFailed || unread == "" && repositoryNotSeenReason(branch.reason) {
			unread = branch.reason
		}
	}
	if !known && !linked.read {
		return noBases(model.ReasonReadFailed)
	}
	missed := !known && c.discoveryFailedFor(check.IssueKey, "")
	if len(compared.bases) == 0 && len(compared.linked) == 0 {
		reason := cmp.Or(unread, model.ReasonNotMerged)
		if missed {
			reason = model.ReasonReadFailed
		}
		compared.reason = reason
	} else {
		compared.reason = ""
		if own.merge.state == mergeAbsent {
			branch, read := c.defaultBranchIn(ctx, repo)
			if branch != noDefaultBranchNamed {
				compared.bases = branchComparison(branch, own.merge).bases
				compared.branchMerge = own.merge
			} else {
				compared.unread = branchReadReason(read)
			}
		} else {
			compared.unread = own.unread
		}
		if c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			compared.unread = model.ReasonReadFailed
		}
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

func (selection afterMergeSelection) comparison() comparison {
	if selection.branch == noDefaultBranchNamed || selection.merge.state == mergeAbsent {
		return noBases(cmp.Or(selection.unread, model.ReasonNotMerged))
	}
	return branchComparison(selection.branch, selection.merge)
}

func (c *ComparisonReader) repositoryBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string, linked bool) comparison {
	if check.When == CheckWhenAfterMerge {
		selection := c.afterMergeIn(ctx, check.IssueKey, repo, linked)
		compared := selection.comparison()
		if c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			if len(compared.bases) == 0 {
				compared.reason = model.ReasonReadFailed
			} else {
				compared.unread = model.ReasonReadFailed
			}
			if selection.merge.state != mergeHeld {
				compared.mergeUnread = model.ReasonReadFailed
			}
		}
		return compared
	}
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read {
		return noBases(model.ReasonReadFailed)
	}
	merged := len(set.pulls) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo))
	compared := c.branchesIn(ctx, check, repo, linked, merged)
	if len(compared.bases) == 0 && compared.reason == "" {
		compared = noBases(c.branchNothingReason(ctx, repo))
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

func (c *ComparisonReader) branchesIn(ctx context.Context, check displaymodel.CheckBlock, repo string, linked, merged bool) comparison {
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read {
		return noBases(model.ReasonReadFailed)
	}
	defaultBranch, _ := c.defaultBranchIn(ctx, repo)
	if defaultBranch == noDefaultBranchNamed {
		return comparison{}
	}
	missed := merged && c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo))
	merge := mergeAnswer{state: mergeAbsent}
	switch {
	case !merged:
		merge.state = mergeNotAsked
	case len(set.pulls) == 0:
	default:
		merge = c.mergeOn(ctx, check.IssueKey, repo, defaultBranch, linked)
	}
	compared := branchComparison(defaultBranch, merge)
	if linked {
		compared.bases[0].Repo = repo
	}
	if missed {
		compared.unread = model.ReasonReadFailed
	}
	return compared
}

func branchComparison(branch string, merge mergeAnswer) comparison {
	return comparison{
		bases:       []model.CheckBasis{{Kind: model.CheckBasisBranch, Branch: branch, MergeCommit: merge.commit}},
		branchMerge: merge,
	}
}

func (c *ComparisonReader) nothingReason(ctx context.Context, issueKey string) string {
	repo, answered := c.RepositoryOf(ctx, issueKey)
	if !answered {
		return model.ReasonReadFailed
	}
	if repo == nil {
		return model.ReasonNoPullRequestOrBranch
	}
	return c.branchNothingReason(ctx, *repo)
}

func (c *ComparisonReader) branchNothingReason(ctx context.Context, repo string) string {
	_, read := c.defaultBranchIn(ctx, repo)
	return branchReadReason(read)
}

func branchReadReason(read delivery.RepositoryRead) string {
	switch read {
	case delivery.RepositoryUnseen:
		return model.ReasonRepositoryUnreadable
	case delivery.RepositoryNoReader:
		return model.ReasonNoGitHubReader
	case delivery.RepositoryReadFailed:
		return model.ReasonReadFailed
	}
	return model.ReasonNoPullRequestOrBranch
}

func repositoryNotSeen(read delivery.RepositoryRead) bool {
	return read == delivery.RepositoryUnseen || read == delivery.RepositoryNoReader
}

func repositoryNotSeenReason(reason string) bool {
	return reason == model.ReasonRepositoryUnreadable || reason == model.ReasonNoGitHubReader
}

func (c *ComparisonReader) learn(ctx context.Context, checks []displaymodel.CheckBlock) {
	c.learnDocs(checks)
	if c.at != NoCommitNamed {
		return
	}
	reads := c.prefetchCommitPulls(ctx, checks)
	c.server.Hooks.afterResultsPrefetch()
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

func (c *ComparisonReader) appliesTo(issueKey, repo, headRepo, branch, headBranch string) []string {
	key := applyKey{issue: issueKey, repo: strings.ToLower(repo), headRepo: strings.ToLower(headRepo), branch: branch, headBranch: headBranch}
	if checks, ok := c.applying[key]; ok {
		return checks
	}
	checks := checkapply.ChecksForPR(c.docs[issueKey], repo, headRepo, branch, headBranch)
	c.applying[key] = checks
	return checks
}

const KeepFetchedBound = 30 * time.Second

func (c *ComparisonReader) keepFetched(ctx context.Context, reads map[[2]string]commitPullRead) {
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
			if _, asked := c.askedPulls[key]; asked {
				continue
			}
			if c.server.CommitPulls.Refuses(repo, result.CommitSHA, c.server.ResultsNow()) || c.answeredElsewhereHolds(repo, result.CommitSHA) {
				continue
			}
			stored, unattributed, err := delivery.HeadStoredAt(c.server.Hooks.beforeStoredHeadsRead(ctx, repo, result.CommitSHA),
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
		read.pulls, read.err = c.readCommitPulls(fetchCtx, read.repo, read.sha, c.server.ResultsNow())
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
	answered, err := delivery.AnsweredCommitPulls(ctx, c.server.Deps.Store.Pool, slices.Compact(shas), c.server.ResultsNow())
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
	return !held || !c.server.Branches.RepositoryFacts(c.branchCarry(), repo).Renamed
}

func (c *ComparisonReader) branchCarry() *delivery.BranchCarry {
	if c.readOnly {
		return &c.carried
	}
	return nil
}

func (c *ComparisonReader) commitStands(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if basis := compared.ciFallbackBasis(result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	var scopedLinked string
	if scope != "" {
		scopedLinked = c.rowRepository(ctx, check.IssueKey, result.CommitRepo)
		repo := c.spelledOnce(scopedLinked)
		if repo == "" {
			own, answered := c.RepositoryOf(ctx, check.IssueKey)
			if !answered {
				return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
			}
			if own != nil {
				repo = *own
			}
		}
		if !strings.EqualFold(scope, repo) && !derivedForScope(compared, result, repo, scope) &&
			!c.derivedAtNamedHead(ctx, check.IssueKey, compared, result, repo, scope) {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		}
	}
	if basis := compared.derivedAt(result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	if named, ok := compared.namedCommit(); ok && named.HeadRepo != "" && named.Commit == result.CommitSHA {
		// A recorded result the results writer named by the issue's link to this pull request stands
		// at it, as on main, under a ci_repo that names the link or under none (namedLinkedRecorded).
		if c.namedLinkedRecorded(ctx, check.IssueKey, result) {
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &named}
		}
		// Under a ci_repo other than the head's commit repository (the parent's), the head is named by
		// its commit repository, so only the CI derived from the record that ci_repo chose, or a
		// CI-absent result written after Dispatch verified the job's absence in that record, stands
		// there, as on the results route; another recorded result does not, though the issue names no
		// repository. Whether the CI-absent result counts is the CI's to say (subjectState).
		if scope != "" && !strings.EqualFold(scope, named.HeadRepo) {
			if ci := compared.namedCI(); result.CIAbsent || ci != nil && ci.Result != "" && ci.Result == result.ID {
				return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &named}
			}
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		}
		holds, answered := c.namedBasisHolds(ctx, check.IssueKey, named, result)
		switch {
		case !answered:
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
		case holds:
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &named}
		}
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if basis := c.resultBasisAt(ctx, check.IssueKey, compared.bases, result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	if compared.unread == "" && compared.mergeUnread == "" {
		switch compared.reason {
		case model.ReasonNoPullRequestOrBranch, model.ReasonNotMerged, model.ReasonNoPullRequestOnBranches:
			return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: scopedLinked}
		case model.ReasonRepositoryUnreadable, model.ReasonNoGitHubReader, model.ReasonReadFailed:
			stands := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason}
			if check.When != docs.CheckWhenBeforeMerge {
				stands.Repo = scopedLinked
			}
			return stands
		}
	}
	if c.at != NoCommitNamed {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if check.When == docs.CheckWhenBeforeMerge || compared.mergeUnread != "" {
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		if owner.linked != "" && repositoryNotSeen(owner.read) {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: branchReadReason(owner.read), Repo: owner.named}
		}
		if unread := cmp.Or(compared.mergeUnread, compared.unread); unread != "" {
			stands := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: unread}
			if owner.linked != "" && c.discoveryFailedFor(check.IssueKey, strings.ToLower(owner.linked)) {
				stands.Repo = owner.named
			}
			return stands
		}
		if owner.linked != "" {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}
		}
		if reason := c.nothingReason(ctx, check.IssueKey); reason != model.ReasonNoPullRequestOrBranch {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason}
		}
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	return c.onNamedBranch(ctx, check, compared, result)
}

func (c comparison) derivedAt(result displaymodel.CheckResult) *model.CheckBasis {
	for _, subject := range c.subjects {
		if read := c.ci[ciHeadKeyOf(subject.repo, subject.basis.Commit)]; read != nil && read.Result != "" && read.Result == result.ID {
			basis := subject.basis
			return &basis
		}
	}
	return nil
}

func (c comparison) ciFallbackBasis(result displaymodel.CheckResult) *model.CheckBasis {
	if !result.CIAbsent || len(c.ciFallbackRepos) == 0 {
		return nil
	}
	if named, ok := c.namedCommit(); ok {
		for key, repos := range c.ciFallbackRepos {
			if key.commit == named.Commit && (c.namedKey == nil || key == *c.namedKey) && FallbackAt(&result, key.repo, key.commit, repos...) {
				return &named
			}
		}
		return nil
	}
	for _, subject := range c.subjects {
		key := ciHeadKeyOf(subject.repo, subject.basis.Commit)
		if repos, held := c.ciFallbackRepos[key]; held && FallbackAt(&result, key.repo, key.commit, repos...) {
			basis := subject.basis
			return &basis
		}
	}
	return nil
}

func basisAt(bases []model.CheckBasis, stands func(model.CheckBasis) bool) *model.CheckBasis {
	at := -1
	for index, basis := range bases {
		if stands(basis) && (at < 0 || bases[at].Merged && !basis.Merged) {
			at = index
		}
	}
	if at < 0 {
		return nil
	}
	found := bases[at]
	return &found
}

func (c *ComparisonReader) resultBasisAt(ctx context.Context, issueKey string, bases []model.CheckBasis, result displaymodel.CheckResult) *model.CheckBasis {
	atCommit := func(basis model.CheckBasis) bool { return basis.Commit == result.CommitSHA }
	found := basisAt(bases, atCommit)
	if found == nil || found.Kind == model.CheckBasisNamed {
		return found
	}
	if own, answered := c.RepositoryOf(ctx, issueKey); !answered || own == nil {
		return found
	}
	repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
	return basisAt(bases, func(basis model.CheckBasis) bool {
		against := basis.Repo
		if basis.HeadRepo != "" {
			against = c.commitRepositoryName(ctx, issueKey, &basis.HeadRepo)
		}
		return atCommit(basis) && (strings.EqualFold(against, repo) || c.linkedParentBasis(ctx, issueKey, basis, result))
	})
}

// linkedParentBasis is whether basis, the basis of a pull request whose head is another repository's
// commit (HeadRepo), is the head of a parent's pull request the issue links at which result is
// recorded under that link (LinkedParentHeadRecorded). Main named that head by the parent, so the
// result stood at it. A failed read of the issue's heads names no such pull request.
func (c *ComparisonReader) linkedParentBasis(ctx context.Context, issueKey string, basis model.CheckBasis, result displaymodel.CheckResult) bool {
	if basis.HeadRepo == "" || basis.PullRequest == nil {
		return false
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool {
		return head.Number == *basis.PullRequest && strings.EqualFold(head.Repo, basis.Repo) && head.HeadSHA == basis.Commit &&
			LinkedParentHeadRecorded(head, result)
	})
}

func (c *ComparisonReader) onNamedBranch(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	exactRefs := compared.exactRefs
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
	}
	walked, named, rowNamed := *repo, "", false
	if owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo); owner.linked != "" {
		namesRepository := func(basis model.CheckBasis) bool {
			return strings.EqualFold(basis.Repo, owner.named)
		}
		rowNamed = !slices.ContainsFunc(compared.bases, namesRepository) &&
			!slices.ContainsFunc(compared.linked, namesRepository)
		compared = c.linkedBranchBases(ctx, check, owner.linked)
		if len(compared.bases) == 0 {
			if compared.reason == model.ReasonNotMerged {
				return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}
			}
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason, Repo: owner.named}
		}
		walked, named = owner.linked, owner.named
	}
	if compared.unread != "" {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.unread, Repo: named}
	}
	merge := compared.branchMerge
	if len(compared.bases) == 0 || merge.state == mergeAbsent {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
	}
	defaultBranch, read := c.defaultBranchIn(ctx, walked)
	basis := compared.bases[0]
	var answer delivery.BranchAnswer
	if exactRefs[[3]string{strings.ToLower(walked), basis.Branch, result.CommitSHA}] {
		answer = c.onExactBranch(ctx, walked, basis.Branch, result.CommitSHA)
	} else {
		answer = c.onBranch(ctx, walked, basis.Branch, result.CommitSHA)
	}
	if check.When == CheckWhenAfterMerge && repositoryNotSeen(read) &&
		answer == delivery.BranchUnknown && merge.state != mergeUnknown {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: branchReadReason(read), Repo: named}
	}
	if answer == delivery.BranchCarries {
		switch merge.state {
		case mergeUnknown:
			answer = delivery.BranchUnknown
		case mergeHeld:
			switch c.holds(ctx, walked, result.CommitSHA, merge.commit) {
			case delivery.DoesNotHold:
				answer = delivery.BranchDoesNotCarry
			case delivery.HoldUnknown:
				answer = delivery.BranchUnknown
			}
		}
		if answer == delivery.BranchCarries {
			if rowNamed {
				basis.Repo = named
			}
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &basis}
		}
	}
	if answer == delivery.BranchUnknown || answer == delivery.BranchUnseen || defaultBranch == noDefaultBranchNamed {
		reason := model.ReasonReadFailed
		if repositoryNotSeen(read) && answer != delivery.BranchUnknown {
			reason = branchReadReason(read)
		}
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason, Repo: named}
	}
	return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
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
	c.server.Hooks.beforeResultsReadThrough(ctx, repo, sha)
	stored, unattributed, err := c.headStoredAt(ctx, repo, sha, issue)
	switch {
	case err != nil:
		c.discoveryFailed(issue, repo)
		return true
	case stored && !unattributed:
		return true
	}
	pair := [2]string{repo, sha}
	if failed, asked := c.askedPulls[pair]; asked {
		if failed || unattributed {
			c.discoveryFailed(issue, repo)
			return true
		}
		return false
	}
	c.server.Hooks.beforeResultsClaim(ctx, repo, sha)
	discovered := c.discover(ctx, repo, sha, issue, reads[pair])
	if discovered.cancelled {
		return false
	}
	c.askedPulls[pair] = discovered.failed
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

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
}

func (c *ComparisonReader) discover(ctx context.Context, repo, sha, issue string, read commitPullRead) commitDiscovery {
	if c.answeredElsewhereHolds(repo, sha) {
		return commitDiscovery{}
	}
	now := c.server.ResultsNow()
	if !c.readOnly && c.server.CommitPulls.Claim(repo, sha, now) {
		c.server.Hooks.afterResultsClaim(ctx, repo, sha)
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

func (c *ComparisonReader) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		return c.readCommitPulls(ctx, repo, sha, now)
	}
	return read.pulls, read.err
}

func (c *ComparisonReader) readCommitPulls(ctx context.Context, repo, sha string, now time.Time) (delivery.CommitPulls, error) {
	read := c.server.Deps.Attributor.ReadCommitPullsForWrite
	if c.readOnly {
		read = c.server.Deps.Attributor.ReadCommitPulls
	}
	return read(ctx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), &c.messages, repo, sha, now)
}

func (c *ComparisonReader) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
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
	c.server.Hooks.afterResultsStore(ctx, repo, sha, storeErr)
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
	}
	failed := readErr != nil || unattributedPast(pulls, sha, issue)
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(storeErr)...)...)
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

func (c *ComparisonReader) holdsUntilHeadMoves(ctx context.Context, repo string, pulls delivery.CommitPulls) bool {
	if pulls.OtherBase {
		return false
	}
	if facts := c.server.Branches.RepositoryFacts(c.branchCarry(), repo); facts.Fork || facts.Renamed {
		return false
	}
	if c.eventsArrive == nil {
		arrive, err := delivery.PullRequestEventsArrive(ctx, c.server.Deps.Store.Pool)
		if err != nil {
			slog.Warn("dispatch: read whether GitHub's pull request deliveries arrive", apirefusal.LogFields(err)...)
			if ctx.Err() != nil {
				return false
			}
		}
		c.eventsArrive = &arrive
	}
	return *c.eventsArrive
}

const RecordAnsweredBound = 5 * time.Second

func (c *ComparisonReader) recordAnswered(ctx, recordOn context.Context, repo, sha string, notBefore time.Time) {
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = c.server.Clock().WithTimeout(context.WithoutCancel(ctx), RecordAnsweredBound)
		defer cancel()
	}
	renamed := c.server.Branches.RepositoryFacts(c.branchCarry(), repo).Renamed
	if err := delivery.RecordCommitPullAnswered(recordOn, c.server.Deps.Store.Pool, repo, sha, notBefore, c.server.ResultsNow(), renamed); err != nil {
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
}

func (c *ComparisonReader) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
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
		append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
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
	stored, unattributed, err = delivery.HeadStoredAt(c.server.Hooks.beforeStoredHeadsRead(ctx, repo, sha), c.server.Deps.Store.Pool, repo, sha, issueKey, c.answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
	return stored, unattributed, err
}

func (c *ComparisonReader) RepositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	if memoized, held := c.repos[issueKey]; held {
		return memoized.Repo, memoized.answered
	}
	answer := CheckIssueRepository(ctx, c.server.Deps.Store.Pool, issueKey)
	c.repos[issueKey] = answer
	return answer.Repo, answer.answered
}

func (c *ComparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, memoized := c.defaults[repo]; memoized {
		c.usedDefaults[repo] = answer
		return answer.branch, answer.read
	}
	var branch string
	var read delivery.RepositoryRead
	if c.readOnly {
		branch, read = c.server.Branches.ReadDefaultBranchOf(ctx, c.server.Deps.ResultsGitHubForAPI(), &c.carried, repo, c.server.ResultsNow())
	} else {
		branch, read = c.server.Branches.DefaultBranchOf(ctx, c.server.Deps.ResultsGitHubForAPI(), c.server.BranchWrite(), repo, c.server.ResultsNow())
	}
	c.defaults[repo] = defaultBranchAnswer{branch: branch, read: read}
	c.usedDefaults[repo] = c.defaults[repo]
	return branch, read
}

func (c *ComparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	if compared, memoized := c.commits[memo]; memoized {
		c.usedCommits[memo] = compared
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
	c.commits[memo] = comparedBranchCommit{answer: answer, stored: stored}
	c.usedCommits[memo] = c.commits[memo]
	return answer
}

func (c *ComparisonReader) onExactBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := [3]string{repo, branch, sha}
	if answer, ok := c.exactCommits[key]; ok {
		return answer
	}
	contains, err := c.server.ExactResultCommitOnBranch(ctx, repo, branch, sha)
	answer := delivery.BranchUnknown
	if err == nil {
		answer = delivery.BranchDoesNotCarry
		if contains {
			answer = delivery.BranchCarries
		}
	}
	c.exactCommits[key] = answer
	return answer
}

func (c *ComparisonReader) supersessionBranchCommits(ctx context.Context, check displaymodel.CheckBlock, live bool) map[[3]string]bool {
	if live || check.When != CheckWhenAfterMerge && check.When != CheckWhenDefaultBranch {
		return nil
	}
	var commits map[[3]string]bool
	for _, result := range check.Results {
		if result.Supersession == nil || result.Retracted != nil {
			continue
		}
		if commits == nil {
			commits = make(map[[3]string]bool)
		}
		repo := cmp.Or(c.rowRepository(ctx, check.IssueKey, result.CommitRepo), check.Repo)
		commits[[3]string{strings.ToLower(repo), result.Supersession.LaterContext.Branch, result.CommitSHA}] = true
	}
	return commits
}
