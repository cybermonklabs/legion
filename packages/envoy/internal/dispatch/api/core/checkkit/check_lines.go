package checkkit

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CheckLinesAsk names one read of where each check of an issue stands. Reader is the person or the
// agent that the lines are for. ReadOnly stores nothing of what the read learns from GitHub. At is
// the full id of the one commit to judge each check at, or NoCommitNamed. AsOf is the past time to
// read at, or nil for now. Heads gives each line what its check was compared with, and how the
// check stands at each head. Trees gives each text its display tree. Place is the JSON pointer of
// the lines in the caller's answer, by which a read at a past time names what it leaves out.
type CheckLinesAsk struct {
	Issue    string       `json:"-" dispatch:"private"`
	Reader   model.Viewer `json:"-" dispatch:"private"`
	ReadOnly bool         `json:"-" dispatch:"private"`
	At       string       `json:"-" dispatch:"private"`
	AsOf     *asof.Cut    `json:"-" dispatch:"private"`
	Heads    bool         `json:"-" dispatch:"private"`
	Trees    bool         `json:"-" dispatch:"private"`
	Place    string       `json:"-" dispatch:"private"`
}

// CheckLine is where one check stands. In a read of now its results are those of today's form
// results=standing (keepResultsToShow): the newest that the reader sees, the ones that pass_stands
// and ci name, and, of those that count, the newest, the newest that is not retracted, the newest
// under the present words and the newest under these at each commit at a basis, each with what it
// replaces. At a past time they are the newest result and what that one replaces. Its result_count
// counts every result that the reader sees.
type CheckLine struct {
	displaymodel.CheckBlock
	ComparedNothing string `json:"compared_nothing,omitempty" enum:"no_pull_request,no_repository,repository_unreadable,no_github_reader,read_failed,not_merged,no_pull_request_on_branches"`
}

// ReadCheckLines answers one line for each check of the issue's Verification, in the order of the
// document, and none where the issue holds no Verification. It refuses At with AsOf, since where a
// commit stands is a read of GitHub now. The caller refuses an issue that Reader does not see.
func (s *Server) ReadCheckLines(ctx context.Context, ask CheckLinesAsk) ([]CheckLine, error) {
	ctx = core.WithHeldViewer(ctx, ask.Reader)
	if ask.AsOf != nil {
		ctx = asof.WithCut(ctx, *ask.AsOf)
	}
	if ask.At != NoCommitNamed && !commitid.Valid(ask.At) {
		return nil, core.Errorf(apicode.InvalidQuery, "at must be a commit of %s", commitid.Words)
	}
	if err := apiform.RefuseFormAtCut(ctx, ask.At != NoCommitNamed, "at", "where a commit stands is a read of GitHub now"); err != nil {
		return nil, err
	}
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	trees := s.ReadDisplayTrees(ctx, ask.Trees)
	artifact, repo, checks, err := s.verificationChecks(ctx, ask.Issue, trees, nil)
	if err != nil {
		return nil, err
	}
	if len(checks) == 0 {
		return []CheckLine{}, nil
	}
	read := lineRead{server: s, artifact: artifact.ID, checks: checks, seen: core.IssueKeySeen(ctx)}
	if read.groups, err = loadResultGroups(ctx, s.Deps.Store.Pool, artifact.ID, checks); err != nil {
		return nil, err
	}
	var reader *ComparisonReader
	if _, atCut := asof.CutFrom(ctx); atCut {
		err = read.atTheCut(ctx, ask.Place)
	} else {
		reader, err = read.now(ctx, ask, repo)
	}
	if err != nil {
		return nil, err
	}
	if err := loadObserved(ctx, s.Deps.Store.Pool, checks); err != nil {
		return nil, err
	}
	for index := range checks {
		for i := range checks[index].Results {
			result := &checks[index].Results[i]
			trees.Text(&result.ObservedTree, result.Observed)
		}
	}
	trees.Resolve()
	lines := make([]CheckLine, len(checks))
	for index, check := range checks {
		lines[index] = CheckLine{CheckBlock: check, ComparedNothing: reader.NothingComparedV2(ctx, check)}
	}
	return lines, nil
}

const (
	ReasonNoPullRequest = "no_pull_request"
	ReasonNoRepository  = "no_repository"
)

// NothingComparedV2 names why check was compared with nothing, in the words of /api/v2.
func (c *ComparisonReader) NothingComparedV2(ctx context.Context, check displaymodel.CheckBlock) string {
	if check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
		return check.ComparedNothing
	}
	if repo, answered := c.RepositoryOf(ctx, check.IssueKey); answered && repo == nil {
		return ReasonNoRepository
	}
	return ReasonNoPullRequest
}

type lineRead struct {
	server   *Server
	artifact string
	checks   []displaymodel.CheckBlock
	groups   map[string][]resultGroup
	seen     func(issue string) bool
}

func (read lineRead) atTheCut(ctx context.Context, place string) error {
	var want wantedResults
	for _, check := range read.checks {
		want.addNewest(read.groups[check.BlockID], func(group resultGroup) bool { return read.seen(group.issue) })
	}
	if err := read.fill(ctx, want); err != nil {
		return err
	}
	for index := range read.checks {
		check := &read.checks[index]
		withholdUnseenResults(ctx, check, comparison{})
		read.keep(check)
		ordinary := slices.ContainsFunc(read.groups[check.BlockID], func(group resultGroup) bool {
			return !group.ciAbsent && read.seen(group.issue)
		})
		checkAtTheCut(ctx, check, asof.ElementsOf(place)(index), ValidCICheck(*check, ordinary))
	}
	return nil
}

func (read lineRead) now(ctx context.Context, ask CheckLinesAsk, repo core.RepositoryAnswer) (*ComparisonReader, error) {
	named := ask.At != NoCommitNamed
	release, finishLearning, err := read.server.takeComparisonSlot(ctx, ask.Issue, !named, !named && !ask.ReadOnly)
	if err != nil {
		return nil, err
	}
	defer finishLearning()
	defer release()
	reader := NewComparisonReader(read.server.Server, ask.At, ask.ReadOnly, map[string]core.RepositoryAnswer{ask.Issue: repo})
	reader.ShareGitHubFacts(ctx)
	reader.readsAhead = true
	reader.resultBases = !named && slices.ContainsFunc(read.checks, func(check displaymodel.CheckBlock) bool {
		return check.When == CheckWhenAfterMerge && len(read.groups[check.BlockID]) != 0
	})
	if err := read.wordsAhead(ctx, reader); err != nil {
		return nil, err
	}
	ctx = store.WithBackgroundPass(ctx)
	reader.Learn(ctx, read.grouped())
	finishLearning()
	want, err := read.choose(ctx, reader)
	if err != nil {
		return nil, err
	}
	if err := read.fill(ctx, want); err != nil {
		return nil, err
	}
	if reader.HeadCI, err = read.server.DeriveCIResults(ctx, reader, ask.Issue, read.checks, nil); err != nil {
		return nil, err
	}
	for index := range read.checks {
		check := &read.checks[index]
		compared, err := reader.Answer(ctx, check)
		if err != nil {
			return nil, err
		}
		withholdUnseenResults(ctx, check, compared)
		if !named && check.When == CheckWhenAfterMerge {
			reader.placeAfterMergeResults(ctx, check)
		}
		read.keep(check)
		if !ask.Heads {
			check.ComparedWith, check.PassStands.Subjects = check.ComparedWith[:0], nil
		}
	}
	return reader, delivery.RequestCIWholeReads(ctx, read.server.Deps.Store.Pool, reader.WholeReads)
}

func (read lineRead) grouped() []displaymodel.CheckBlock {
	checks := slices.Clone(read.checks)
	for index := range checks {
		for _, group := range read.groups[checks[index].BlockID] {
			checks[index].Results = append(checks[index].Results, group.result())
		}
	}
	return checks
}

func (read lineRead) keep(check *displaymodel.CheckBlock) {
	count := 0
	for _, group := range read.groups[check.BlockID] {
		if read.seen(group.issue) {
			count += group.count
		}
	}
	for _, result := range check.Results {
		if strings.HasPrefix(result.ID, core.CiResultIDPrefix) {
			count++
		}
	}
	check.ResultCount = &count
	if len(check.Results) == 0 {
		check.Results = []displaymodel.CheckResult{}
		return
	}
	keepResultsToShow(check)
}
