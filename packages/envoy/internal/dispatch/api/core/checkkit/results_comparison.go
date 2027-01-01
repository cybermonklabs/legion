package checkkit

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

func NewGitHubFacts() *core.GitHubFacts {
	facts := &core.GitHubFacts{
		Defaults:       map[string]core.DefaultBranchAnswer{},
		HoldAnswers:    map[[3]string]core.HoldRead{},
		Commits:        map[[3]string]core.ComparedBranchCommit{},
		ExactCommits:   map[[3]string]delivery.BranchAnswer{},
		ExactConfirmed: map[[3]string]bool{},
		CiRuns:         map[string]core.CiHeadRead{},
		AskedPulls:     map[[2]string]bool{},
	}
	facts.Fills.Answers, facts.Fills.Messages = &facts.Answers, &facts.Messages
	return facts
}

type GitHubFactsKey struct{}

func WithGitHubFacts(ctx context.Context, facts *core.GitHubFacts) context.Context {
	return context.WithValue(ctx, GitHubFactsKey{}, facts)
}

// IssueGitHubFacts holds GitHub's answers to the check reads of each issue that one write closes. An
// issue keeps its answers when a schema install repeats the write, so GitHub is asked nothing twice
// for it. It takes none of another issue's, and a second read of it within one run of the write drops
// its own: GitHub can answer otherwise by then.
type IssueGitHubFacts map[string]*core.GitHubFacts

// Under gives the check reads of issue under ctx that issue's answers.
func (f IssueGitHubFacts) Under(ctx context.Context, issue string) context.Context {
	facts, held := f[issue]
	if !held {
		facts = NewGitHubFacts()
		f[issue] = facts
	}
	return WithGitHubFacts(ctx, facts)
}

type ComparisonReader struct {
	*core.GitHubFacts `dispatch:"private"`
	Used              core.UsedAnswers `json:"-" dispatch:"private"`
	server            *core.Server
	storeReads        *delivery.StoreReads
	words             CheckWordsMemo
	ReadOnly          bool `json:"-" dispatch:"private"`
	resultBases       bool
	at                string
	repos             map[string]core.RepositoryAnswer
	repositoryIDs     map[string]repositoryIDAnswer
	bases             map[comparisonKey]comparison
	issueHeads        map[string][]delivery.AttributedHead
	docs              map[string]checkapply.Doc
	applying          map[applyKey][]string
	gateHeads         *GateOpenHeads
	headGeneration    uint64
	linkedBases       map[[3]string]comparison
	linkedMerges      map[string]linkedMergesAnswer
	mergeSets         map[mergeSetKey]mergeSet
	mergeTargets      map[mergeTargetKey]mergeTargetRead
	currentNames      map[string]repositoryAnswer
	afterMerges       map[[2]string]afterMergeSelection
	landingSets       map[landingKey]mergeSet
	readThroughs      map[[3]string]struct{}
	recordedBranches  map[[2]string]core.RecordedBranchHead
	branchFetches     map[[3]string]*delivery.BranchComparison
	HeadCI            map[string]map[CiHeadKey]*model.CheckCI `json:"-" dispatch:"private"`
	ciFallbackRepos   map[string]map[CiHeadKey][]string
	WholeReads        []delivery.CIWholeRead          `json:"-" dispatch:"private"`
	Deploys           map[string]CurrentDeploysAnswer `json:"-" dispatch:"private"`
	spellings         map[string]string
	failedDiscoveries map[string]map[string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
	storedPulls       delivery.StoredCommitPulls
	recordedAnswer    bool
	mergesCompared    bool
}

type applyKey struct {
	issue, repo, headRepo, branch, headBranch string
}

type comparisonKey struct {
	issue, when, branches, repo string
}

const NoCommitNamed = ""

// comparison is what a check's results are compared with. at is the issue's own repository as the
// read of its merges took it (mergeTargetOf): whether the read crossed names, and the name it asks
// GitHub about the repository's branches and commits under (mergeRepository.asked).
type comparison struct {
	bases       []model.CheckBasis
	at          mergeRepository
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
	ci           map[CiHeadKey]*model.CheckCI
	live         bool
	program      string
	deploy       *displaymodel.CheckDeploy
	exactRefs    map[[3]string]bool
	deployHolds  model.ResultCommitStands
	deployReason string

	ciFallbackRepos map[CiHeadKey][]string

	// namedKey is, in the gate's read for a parent's pull request at its head (namedBasis), the CI
	// key of that head; nil elsewhere.
	namedKey *CiHeadKey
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
func (c *ComparisonReader) namedBasis(ctx context.Context, issueKey string) (model.CheckBasis, *CiHeadKey, error) {
	basis := model.CheckBasis{Kind: model.CheckBasisNamed, Commit: c.at}
	if c.gateHeads == nil {
		return basis, nil, nil
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	err = c.server.Hooks.AfterNamedBasisHeadsRead(err)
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

// derivedForScope is whether result, a result Dispatch derived from CI (core.CiResultIDPrefix) or a
// CI-absent result Dispatch wrote after it verified the job's absence in the CI record the check
// reads (resultCIRecords), is at a head a basis compared names under both scope and the result's
// repository (repo): a parent's pull request whose head is the fork's commit, whose CI record the
// check's ci_repo chose (SelectCIRecords). Under a ci_repo of the parent, only that CI, or the fallback
// its absence allows, stands at the head; a recorded result does not, since the head is named by its
// commit repository, unless the results writer recorded it under the issue's link to that pull
// request (LinkedParentHeadRecorded). Whether the fallback counts is the CI's to say (subjectState's
// allowFallback).
func derivedForScope(compared comparison, result displaymodel.CheckResult, repo, scope string) bool {
	if !strings.HasPrefix(result.ID, core.CiResultIDPrefix) && !result.CIAbsent {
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
	derived := strings.HasPrefix(result.ID, core.CiResultIDPrefix)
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

type repositoryIDAnswer struct {
	id   int64
	read bool
}

func NewComparisonReader(s *core.Server, at string, readOnly bool, repos map[string]core.RepositoryAnswer) *ComparisonReader {
	reader := &ComparisonReader{
		GitHubFacts: NewGitHubFacts(),
		Used:        core.NewUsedAnswers(),
		server:      s, ReadOnly: readOnly,
		at: at, repos: repos,
		repositoryIDs:  map[string]repositoryIDAnswer{},
		bases:          map[comparisonKey]comparison{},
		issueHeads:     map[string][]delivery.AttributedHead{},
		docs:           map[string]checkapply.Doc{},
		applying:       map[applyKey][]string{},
		linkedBases:    map[[3]string]comparison{},
		linkedMerges:   map[string]linkedMergesAnswer{},
		mergeSets:      map[mergeSetKey]mergeSet{},
		mergeTargets:   map[mergeTargetKey]mergeTargetRead{},
		afterMerges:    map[[2]string]afterMergeSelection{},
		landingSets:    map[landingKey]mergeSet{},
		readThroughs:   map[[3]string]struct{}{},
		spellings:      map[string]string{},
		completionMark: s.CommitPulls.Completions(),
		storedPulls:    delivery.StoredCommitPulls{},
	}
	reader.Fills.ReadOnly = readOnly
	return reader
}

func (c *ComparisonReader) ShareGitHubFacts(ctx context.Context) {
	if facts, held := ctx.Value(GitHubFactsKey{}).(*core.GitHubFacts); held {
		facts.Fills.ReadOnly = c.ReadOnly
		c.GitHubFacts = facts
	}
}

const noMergedBranch = ""

const noDefaultBranchNamed = ""

func (c *ComparisonReader) comparisonOf(ctx context.Context, check *displaymodel.CheckBlock) comparison {
	if repo, answered := c.RepositoryOf(ctx, check.IssueKey); answered && repo != nil {
		check.Repo = *repo
	}
	compared := c.comparedWith(ctx, *check)
	compared.ci = c.HeadCI[check.BlockID]
	compared.ciFallbackRepos = c.ciFallbackRepos[check.BlockID]
	compared.exactRefs = c.supersessionBranchCommits(ctx, *check, compared.live, compared.at)
	return compared
}

func (c *ComparisonReader) Answer(ctx context.Context, check *displaymodel.CheckBlock) (comparison, error) {
	compared := c.comparisonOf(ctx, check)
	check.ComparedWith = compared.served()
	check.ComparedNothing = compared.reason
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

// PrepareAnswers chooses what each of checks is compared with, asks GitHub side by side whether the
// default branch carries the commits that their answers (Answer) still ask it about, and then reads
// what CI says of the checks that CI proves. CI goes last, because choosing a comparison can learn
// that a merged pull request is another issue's, which moves the heads that CI is read at. That
// holds for a check without a result too, so it is chosen for like the others. Where two
// merges or more were compared, the choices of the checks after the merge are then forgotten and made
// again as those checks are answered, one for all that share a `when` and a repository: an answer can
// learn that one merge of the issue holds another, and a later choice depends on that.
func (c *ComparisonReader) PrepareAnswers(ctx context.Context, issueKey string, checks []displaymodel.CheckBlock, gate *CiGate) error {
	c.settleComparisons(ctx, checks)
	c.prefetchBranchComparisons(ctx, checks)
	c.forgetMergeChoices()
	headCI, err := Of(c.server).DeriveCIResults(ctx, c, issueKey, checks, gate)
	if err != nil {
		return err
	}
	c.HeadCI = headCI
	return nil
}

func (c *ComparisonReader) settleComparisons(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != NoCommitNamed {
		return
	}
	for {
		generation := c.Fills.Generation
		for _, check := range checks {
			c.comparedWith(ctx, check)
		}
		if generation == c.Fills.Generation {
			return
		}
	}
}

//carry:part results_commit_stands.go

func fetchSideBySide(ctx context.Context, atOnce, count int, fetch func(ctx context.Context, index int)) {
	group, groupCtx := duty.NewGroup(ctx, atOnce)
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
	scope := CiRepoScope(check)
	key := comparisonKeyFor(check, scope)
	for {
		if c.headGeneration != c.Fills.Generation {
			c.clearHeadComparisons()
		}
		generation := c.Fills.Generation
		compared, held := c.bases[key]
		if !held {
			if check.When == docs.CheckWhenBeforeMerge {
				compared = c.headBases(ctx, check, scope)
			} else {
				compared = c.branchBases(ctx, check)
			}
		}
		answer := c.withLiveDeploy(ctx, check, compared)
		if generation != c.Fills.Generation {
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
	clear(c.mergeTargets)
	clear(c.afterMerges)
	clear(c.landingSets)
	c.headGeneration = c.Fills.Generation
}

func (c *ComparisonReader) forgetMergeChoices() {
	if !c.mergesCompared {
		return
	}
	clear(c.linkedBases)
	clear(c.afterMerges)
	maps.DeleteFunc(c.bases, func(key comparisonKey, _ comparison) bool {
		return key.when != docs.CheckWhenBeforeMerge
	})
}

//carry:part results_branch_bases.go

//carry:part results_commit_pulls.go

func (c *ComparisonReader) branchCarry() *delivery.BranchCarry {
	if c.ReadOnly {
		return &c.Carried
	}
	return nil
}

//carry:part results_commit_stands.go

//carry:part results_commit_pulls.go

//carry:part results_commit_pull_reads.go

//carry:part results_commit_pulls.go

func (c *ComparisonReader) RepositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	if memoized, held := c.repos[issueKey]; held {
		return memoized.Repo, memoized.Answered
	}
	answer := core.CheckIssueRepository(ctx, c.server.Deps.Store.Pool, issueKey)
	c.repos[issueKey] = answer
	return answer.Repo, answer.Answered
}

// ownRepositoryID is GitHub's id that the issue's project recorded for the repository the issue
// resolves to (delivery.IssueRepositoryID), 0 where it recorded none, and read false where the
// store did not answer.
func (c *ComparisonReader) ownRepositoryID(ctx context.Context, issueKey string) (int64, bool) {
	if memoized, held := c.repositoryIDs[issueKey]; held {
		return memoized.id, memoized.read
	}
	id, err := delivery.IssueRepositoryID(ctx, c.server.Deps.Store.Pool, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the GitHub repository id of a check's issue", append([]any{"issue", issueKey}, apirefusal.LogFields(err)...)...)
	}
	answer := repositoryIDAnswer{id: id, read: err == nil}
	c.repositoryIDs[issueKey] = answer
	return answer.id, answer.read
}

func (c *ComparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, memoized := c.Defaults[repo]; memoized {
		c.Used.Defaults[repo] = answer
		return answer.Branch, answer.Read
	}
	var branch string
	var read delivery.RepositoryRead
	if c.ReadOnly {
		branch, read = c.server.Branches.ReadDefaultBranchOf(ctx, c.server.Deps.ResultsGitHubForAPI(), &c.Carried, repo, Of(c.server).ResultsNow())
	} else {
		branch, read = c.server.Branches.DefaultBranchOf(ctx, c.server.Deps.ResultsGitHubForAPI(), Of(c.server).BranchWrite(), repo, Of(c.server).ResultsNow())
	}
	c.Defaults[repo] = core.DefaultBranchAnswer{Branch: branch, Read: read}
	c.Used.Defaults[repo] = c.Defaults[repo]
	return branch, read
}

//carry:part results_commit_stands.go
