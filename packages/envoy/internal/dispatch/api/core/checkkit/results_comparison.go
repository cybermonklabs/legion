package checkkit

import (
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
	holdFetches       map[[3]string]*delivery.HoldRead
	answering         []checkCommits
	heldAsked         map[heldQuestion]bool
	HeadCI            map[string]map[CiHeadKey]*model.CheckCI `json:"-" dispatch:"private"`
	WholeReads        []delivery.CIWholeRead                  `json:"-" dispatch:"private"`
	Deploys           map[string]CurrentDeploysAnswer         `json:"-" dispatch:"private"`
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
	issue, repo, branch string
}

type comparisonKey struct {
	issue, when, branches, repo string
}

const NoCommitNamed = ""

// comparison is what a check's results are compared with. at is the issue's own repository as the
// read of its merges took it (mergeTargetOf): whether the read crossed names, and the name it asks
// GitHub about the repository's branches and commits under (mergeRepository.asked).
type comparison struct {
	bases        []model.CheckBasis
	at           mergeRepository
	branchMerge  mergeAnswer
	linked       []model.CheckBasis
	reason       string
	unread       string
	mergeUnread  string
	subjects     []headSubject
	unordered    bool
	headReadErr  error
	ci           map[CiHeadKey]*model.CheckCI
	live         bool
	program      string
	deploy       *displaymodel.CheckDeploy
	exactRefs    map[[3]string]bool
	deployHolds  model.ResultCommitStands
	deployReason string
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

type headSubject struct {
	basis model.CheckBasis
	repo  string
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
		holdFetches:    map[[3]string]*delivery.HoldRead{},
		heldAsked:      map[heldQuestion]bool{},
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
	return c.ofCheck(ctx, check, c.comparedWith(ctx, *check))
}

func (c *ComparisonReader) ofCheck(ctx context.Context, check *displaymodel.CheckBlock, compared comparison) comparison {
	if repo, answered := c.RepositoryOf(ctx, check.IssueKey); answered && repo != nil {
		check.Repo = *repo
	}
	compared.ci = c.HeadCI[check.BlockID]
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
// default branch carries the commits that their answers (Answer) still ask it about, those that the
// programs of production checks run included, compares those builds, and then reads what CI says of
// the checks that CI proves. CI goes last, because choosing a comparison can learn that a merged pull
// request is another issue's, which moves the heads that CI is read at. That holds for a check
// without a result too, so it is chosen for like the others.
//
// Where two merges or more were compared, the choices of the checks after the merge are forgotten
// before the builds are compared, and again before the checks are answered. They are made again in
// the document's order, one for all that share a `when` and a repository, since an answer can learn
// that one merge of the issue holds another, and a later choice depends on that.
//
// For the same reason GitHub's answers about whether a commit holds a merge are not stored ahead of
// their use. The first answer that needs one asks side by side for the commits of the checks with the
// same `when` and repository that are compared with that merge (prefetchHolds), and each answer
// stores its own. The merge window's Git store is asked before GitHub, one pair after another, since
// one answer that it is busy ends its use for the whole request (delivery.StoreReads).
func (c *ComparisonReader) PrepareAnswers(ctx context.Context, issueKey string, checks []displaymodel.CheckBlock, gate *CiGate) error {
	c.settleComparisons(ctx, checks, c.chosenFor)
	running := c.runningCommits(ctx, checks)
	c.prefetchBranchComparisons(ctx, slices.Concat(running, recordedCommits(checks)))
	c.answersFor(running)
	c.forgetMergeChoices()
	c.settleComparisons(ctx, checks, c.comparedWith)
	c.forgetMergeChoices()
	headCI, err := Of(c.server).DeriveCIResults(ctx, c, issueKey, checks, gate)
	if err != nil {
		return err
	}
	c.HeadCI = headCI
	c.answersFor(slices.Concat(running, recordedCommits(checks)))
	return nil
}

func (c *ComparisonReader) settleComparisons(ctx context.Context, checks []displaymodel.CheckBlock, compare func(context.Context, displaymodel.CheckBlock) comparison) {
	if c.at != NoCommitNamed {
		return
	}
	for {
		generation := c.Fills.Generation
		for _, check := range checks {
			compare(ctx, check)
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
	for {
		compared := c.chosenFor(ctx, check)
		generation := c.Fills.Generation
		if compared.live {
			compared = c.withLiveDeploy(ctx, check, compared)
		}
		if generation == c.Fills.Generation {
			return compared
		}
	}
}

func (c *ComparisonReader) chosenFor(ctx context.Context, check displaymodel.CheckBlock) comparison {
	if c.at != NoCommitNamed {
		return comparison{bases: []model.CheckBasis{{Kind: model.CheckBasisNamed, Commit: c.at}}}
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
		if generation != c.Fills.Generation {
			continue
		}
		c.bases[key] = compared
		compared.live = ReadsTheLiveDeploy(check)
		return compared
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
	clear(c.heldAsked)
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
	if now, shared := c.RepositoriesNow[strings.ToLower(repo)]; shared {
		var carry *delivery.BranchCarry
		if c.ReadOnly {
			carry = &c.Carried
		}
		branch, read, _ = c.server.Branches.KeepRepositoryNow(carry, repo, now, Of(c.server).ResultsNow())
	} else if c.ReadOnly {
		branch, read = c.server.Branches.ReadDefaultBranchOf(ctx, c.server.Deps.ResultsGitHubForAPI(), &c.Carried, repo, Of(c.server).ResultsNow())
	} else {
		branch, read = c.server.Branches.DefaultBranchOf(ctx, c.server.Deps.ResultsGitHubForAPI(), Of(c.server).BranchWrite(), repo, Of(c.server).ResultsNow())
	}
	c.Defaults[repo] = core.DefaultBranchAnswer{Branch: branch, Read: read}
	c.Used.Defaults[repo] = c.Defaults[repo]
	return branch, read
}

//carry:part results_commit_stands.go
