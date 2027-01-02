package checkkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrVerificationMoved says that the issue's Verification lost its approval, or was replaced, after
// ReadLiveVerification. The caller reads both again.
var ErrVerificationMoved = errors.New("the issue's Verification changed while its checks were read")

// ChecksAsk names one read of where the checks of Issue stand. At is the full id of the one commit
// to judge each check at, or NoCommitNamed. ReadOnly stores nothing of what the read learns from
// GitHub. Trees gives each text its display tree. Live is what ReadLiveVerification answered.
type ChecksAsk struct {
	Issue    string                  `json:"-" dispatch:"private"`
	At       string                  `json:"-" dispatch:"private"`
	ReadOnly bool                    `json:"-" dispatch:"private"`
	Trees    bool                    `json:"-" dispatch:"private"`
	Live     *IssueStateVerification `json:"-" dispatch:"private"`
}

// IssueChecks is the checks of an issue with what is recorded for each, as ReadStoredChecks read
// them, and after JudgeChecks also with where each stands. Lines and Heads write its two forms.
type IssueChecks struct {
	read         issueChecks
	ask          ChecksAsk
	seen         func(issue string) bool
	past, judged bool
}

// ReadLiveVerification reads the words of the issue's Verification where no version of it is
// approved, and answers nil otherwise. The document service reads them on a connection of its own,
// which a request that holds a transaction gets none of, so the caller asks for them first.
func (s *Server) ReadLiveVerification(ctx context.Context, issue string) (*IssueStateVerification, error) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return nil, nil
	}
	artifact, held, err := s.VerificationDocument(ctx, s.Deps.Store.Pool, issue, "")
	if err != nil || !held {
		return nil, err
	}
	approved, err := approvedVerificationVersion(ctx, s.Deps.Store.Pool, artifact.ID)
	if err != nil || approved != 0 {
		return nil, err
	}
	return LiveVerification(ctx, s.Deps.Docs, artifact.ID)
}

// LiveVerification is the words of document as they stand now, approved or not.
func LiveVerification(ctx context.Context, documents docs.API, document string) (*IssueStateVerification, error) {
	markdown, err := documents.Text(ctx, document)
	if err != nil {
		return nil, err
	}
	changed, err := documents.ChangedSinceVersion(ctx, document, markdown)
	if err != nil {
		return nil, err
	}
	return &IssueStateVerification{Artifact: document, Markdown: markdown, Unchanged: !changed}, nil
}

// ReadStoredChecks reads on tx alone what Dispatch holds of the checks of an issue and of their
// results, at the past time of ctx where it has one. The reader that ctx carries is the one that the
// forms are for, and the caller has refused an issue that is not in the reader's list.
func (s *Server) ReadStoredChecks(ctx context.Context, tx pgx.Tx, ask ChecksAsk) (IssueChecks, error) {
	if ask.At != NoCommitNamed && !commitid.Valid(ask.At) {
		return IssueChecks{}, core.InputErrorf("at", apicode.InvalidInput, "at must be a commit of %s", commitid.Words)
	}
	if err := apiform.RefuseFormAtCut(ctx, ask.At != NoCommitNamed, "at", "where a commit stands is a read of GitHub now"); err != nil {
		return IssueChecks{}, err
	}
	_, past := asof.CutFrom(ctx)
	stored := IssueChecks{ask: ask, seen: core.IssueKeySeen(ctx), past: past}
	trees := s.ReadDisplayTrees(ctx, ask.Trees)
	var err error
	stored.read, err = s.readIssueChecks(ctx, tx, nil, ask.Issue, core.CheckResultSelectWithoutObserved, trees, ask.Live)
	if err != nil {
		return IssueChecks{}, fmt.Errorf("read the checks of %s: %w", ask.Issue, err)
	}
	trees.ResolveInSnapshot(tx)
	return stored, nil
}

// JudgeChecks says where each of the stored checks and its results stand now. The caller has closed
// the transaction that they were read in: this asks GitHub, and reads none of the stored rows again.
// Where GitHub does not answer, a check says so itself. Checks of a past time stay as they are.
func (s *Server) JudgeChecks(ctx context.Context, stored IssueChecks) (IssueChecks, error) {
	if stored.past || stored.judged {
		return stored, nil
	}
	judged := stored
	judged.judged = true
	if len(stored.read.checks) == 0 {
		return judged, nil
	}
	checks := slices.Clone(stored.read.checks)
	for index := range checks {
		checks[index].Results = slices.Clone(checks[index].Results)
	}
	judged.read.checks = checks
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	named := stored.ask.At != NoCommitNamed
	reader, err := s.judgeIssueChecks(store.WithBackgroundPass(ctx), judged.read, judging{
		at: stored.ask.At, readOnly: stored.ask.ReadOnly, resultBases: !named, queued: !named && !stored.ask.ReadOnly,
		readsAhead: true, seen: stored.seen,
	})
	if reader != nil {
		err = errors.Join(err, delivery.RequestCIWholeReads(ctx, s.Deps.Store.Pool, reader.WholeReads))
	}
	if err != nil {
		return IssueChecks{}, fmt.Errorf("judge the checks of %s: %w", stored.ask.Issue, err)
	}
	trees := s.ReadDisplayTrees(ctx, stored.ask.Trees)
	for index := range checks {
		check := &checks[index]
		check.ComparedNothing = reader.NothingComparedV2(ctx, *check)
		for i := range check.Results {
			if ofCIRun(check.Results[i]) {
				trees.Text(&check.Results[i].ObservedTree, check.Results[i].Observed)
			}
		}
	}
	trees.Resolve()
	return judged, nil
}

// Lines is the short form, in the order of the document. At a past time it names what no record
// gives through asof.LeaveOut, under place, the JSON pointer of the list in the caller's answer.
func (c IssueChecks) Lines(ctx context.Context, place string) []displaymodel.CheckLine {
	checks := c.shown()
	lines := make([]displaymodel.CheckLine, len(checks))
	for index, check := range checks {
		stands := check.PassStands
		stands.Subjects = nil
		lines[index] = displaymodel.CheckLine{
			BlockID: check.BlockID, Ref: check.Ref, Text: check.Text, TextTree: check.TextTree, When: check.When, Branches: check.Branches,
			Subject: check.Subject, Serves: check.Serves, Version: check.Version, Repo: check.Repo, CIUnread: check.CIUnread,
			PassStands: c.ifJudged(&stands), DecidingResults: []displaymodel.DecidingResult{}, ResultCount: recordedCount(check),
		}
		deciding := decidingResults(check)
		for _, result := range check.Results {
			if _, decides := deciding[result.ID]; decides && (c.judged || len(lines[index].DecidingResults) == 0) {
				lines[index].DecidingResults = append(lines[index].DecidingResults, decidingResult(result))
			}
		}
		if c.past {
			at := asof.ElementsOf(place)(index)
			asof.LeaveOut(ctx, at+"/version", at+"/repo", at+"/pass_stands")
			if ValidCICheck(check, HasOrdinaryResult(check.Results)) {
				asof.LeaveOut(ctx, at+"/ci_unread")
			}
			if len(lines[index].DecidingResults) != 0 {
				newest := asof.ElementsOf(at + "/deciding_results")(0)
				asof.LeaveOut(ctx, newest+"/commit_answer", newest+"/check_words_moved")
				if qualificationLeftOut(&check, &check.Results[0]) {
					asof.LeaveOut(ctx, newest+"/not_counted")
				}
			}
		}
	}
	return lines
}

// Heads is the form with what each check was compared with and the results of its CI runs. place is
// as for Lines.
func (c IssueChecks) Heads(ctx context.Context, place string) []displaymodel.CheckWithHeads {
	checks := c.shown()
	heads := make([]displaymodel.CheckWithHeads, len(checks))
	for index, check := range checks {
		heads[index] = displaymodel.CheckWithHeads{
			BlockID: check.BlockID, Ref: check.Ref, IssueKey: check.IssueKey, Repo: check.Repo, ArtifactID: check.ArtifactID,
			Text: check.Text, TextTree: check.TextTree, When: check.When, Surface: check.Surface, Run: check.Run,
			NegativeControl: check.NegativeControl, Serves: check.Serves, Branches: check.Branches, CICheck: check.CICheck,
			CIRepo: check.CIRepo, Subject: check.Subject, Program: check.Program, CI: check.CI, CIUnread: check.CIUnread,
			Version: check.Version, SHA256: check.SHA256, ResultCount: recordedCount(check),
			CIResults:       slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool { return !ofCIRun(result) }),
			ComparedNothing: check.ComparedNothing, PassStands: c.ifJudged(&check.PassStands),
		}
		if c.judged {
			heads[index].ComparedWith = append([]model.CheckBasis{}, check.ComparedWith...)
		}
		if c.past {
			at := asof.ElementsOf(place)(index)
			asof.LeaveOut(ctx, at+"/version", at+"/sha256", at+"/repo", at+"/compared_with", at+"/compared_nothing", at+"/pass_stands")
			if ValidCICheck(check, HasOrdinaryResult(check.Results)) {
				asof.LeaveOut(ctx, at+"/ci", at+"/ci_unread")
			}
		}
	}
	return heads
}

// shown is the checks with the results of the reader's list alone, which JudgeChecks left in them
// after every result had its part in the comparison.
func (c IssueChecks) shown() []displaymodel.CheckBlock {
	if c.judged {
		return c.read.checks
	}
	checks := slices.Clone(c.read.checks)
	for index := range checks {
		withholdUnseenResults(c.seen, &checks[index], comparison{})
	}
	return checks
}

func (c IssueChecks) ifJudged(stands *displaymodel.CheckPassStands) *displaymodel.CheckPassStands {
	if !c.judged {
		return nil
	}
	return stands
}

func decidingResult(result displaymodel.CheckResult) displaymodel.DecidingResult {
	deciding := displaymodel.DecidingResult{
		ID: result.ID, Verdict: result.Verdict, CommitSHA: result.CommitSHA, CreatedAt: result.CreatedAt,
		CheckWordsMoved: result.CheckWordsMoved, NotCounted: result.NotCounted,
	}
	if result.CommitStands != nil {
		deciding.CommitAnswer = result.CommitStands.Answer
	}
	if result.Retracted != nil {
		deciding.RetractedAt = &result.Retracted.CreatedAt
	}
	return deciding
}

// ofCIRun says whether result is one that Dispatch read from a CI run and did not record.
func ofCIRun(result displaymodel.CheckResult) bool {
	return strings.HasPrefix(result.ID, core.CiResultIDPrefix)
}

func recordedCount(check displaymodel.CheckBlock) int {
	count := 0
	for _, result := range check.Results {
		if !ofCIRun(result) {
			count++
		}
	}
	return count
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
