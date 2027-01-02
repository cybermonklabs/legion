package checkkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// errVerificationMoved says that the issue's Verification lost its approval, or was replaced, between the
// read of its live words and the snapshot of its checks.
var errVerificationMoved = errors.New("the issue's Verification changed while its checks were read")

const verificationRounds = 3

// ChecksAsk names one read of where the checks of Issue stand. At is the full id of the one commit
// to judge each check at, or NoCommitNamed. ReadOnly stores nothing of what the read learns from
// GitHub. Trees gives each text its display tree.
type ChecksAsk struct {
	Issue    string `json:"-" dispatch:"private"`
	At       string `json:"-" dispatch:"private"`
	ReadOnly bool   `json:"-" dispatch:"private"`
	Trees    bool   `json:"-" dispatch:"private"`
}

// IssueChecks is the checks of an issue's Verification with the results in the reader's list. Lines and
// Heads write its two forms.
type IssueChecks struct {
	checks []displaymodel.CheckBlock
	past   bool
	ofCI   []bool
}

// ReadChecks reads the checks of an issue and where each stands, or at the past time of ctx what was
// recorded for each. The checks and their results are of one moment: one snapshot holds them, and the
// comparison, which asks GitHub, comes after it and reads none of them again. Where GitHub does not
// answer, a check says so itself. The reader is the one that ctx carries, and the caller has refused an
// issue that is not in the reader's list.
func (s *Server) ReadChecks(ctx context.Context, ask ChecksAsk) (IssueChecks, error) {
	_, past := asof.CutFrom(ctx)
	var read issueChecks
	var err error
	for round := 1; ; round++ {
		read, err = s.readStoredChecks(ctx, ask, past)
		if round == verificationRounds || !errors.Is(err, errVerificationMoved) {
			break
		}
	}
	if err != nil {
		return IssueChecks{}, fmt.Errorf("read the checks of %s: %w", ask.Issue, err)
	}
	var ofCI []bool
	if past {
		for index := range read.checks {
			withholdUnseenResults(ctx, &read.checks[index], comparison{})
		}
		if ofCI, err = read.words.provedByCI(ctx, s.Deps.Store.Pool, read.document, read.checks); err != nil {
			return IssueChecks{}, fmt.Errorf("read what proves the checks of %s: %w", ask.Issue, err)
		}
	} else if len(read.checks) != 0 {
		if err := s.judgeStoredChecks(ctx, ask, read); err != nil {
			return IssueChecks{}, fmt.Errorf("compare the checks of %s: %w", ask.Issue, err)
		}
	}
	return IssueChecks{checks: read.checks, past: past, ofCI: ofCI}, nil
}

func (s *Server) readStoredChecks(ctx context.Context, ask ChecksAsk, past bool) (read issueChecks, err error) {
	var live *IssueStateVerification
	if !past {
		if live, err = s.liveWords(ctx, ask.Issue); err != nil {
			return issueChecks{}, err
		}
	}
	trees := s.ReadDisplayTrees(ctx, ask.Trees)
	err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		read, err = s.readIssueChecks(ctx, tx, nil, ask.Issue, core.CheckResultSelectWithoutObserved, trees, live)
		if err == nil {
			trees.ResolveInSnapshot(tx)
		}
		return err
	})
	return read, err
}

// liveWords are the words of the issue's Verification where no version of it is approved, and nil
// otherwise. The document service reads them on a connection of its own, which the pool refuses to a
// request that holds a transaction, so they are read before the snapshot.
func (s *Server) liveWords(ctx context.Context, issue string) (*IssueStateVerification, error) {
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

func (s *Server) judgeStoredChecks(ctx context.Context, ask ChecksAsk, read issueChecks) error {
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	named := ask.At != NoCommitNamed
	reader, err := s.judgeIssueChecks(store.WithBackgroundPass(ctx), read, judging{
		at: ask.At, readOnly: ask.ReadOnly, resultBases: !named, queued: !named && !ask.ReadOnly,
		readsAhead: true, withhold: true,
	})
	if reader != nil {
		err = errors.Join(err, delivery.RequestCIWholeReads(ctx, s.Deps.Store.Pool, reader.WholeReads))
	}
	if err != nil {
		return err
	}
	trees := s.ReadDisplayTrees(ctx, ask.Trees)
	for index := range read.checks {
		check := &read.checks[index]
		check.ComparedNothing = reader.NothingComparedV2(ctx, *check)
		for i := range check.Results {
			if ofCIRun(check.Results[i]) {
				trees.Text(&check.Results[i].ObservedTree, check.Results[i].Observed)
			}
		}
	}
	trees.Resolve()
	return nil
}

// Lines is the short form, in the order of the document. At a past time it names what no record
// gives through asof.LeaveOut, under place, the JSON pointer of the list in the caller's answer.
func (c IssueChecks) Lines(ctx context.Context, place string) []displaymodel.CheckLine {
	lines := make([]displaymodel.CheckLine, len(c.checks))
	for index, check := range c.checks {
		stands := check.PassStands
		stands.Subjects = nil
		lines[index] = displaymodel.CheckLine{
			BlockID: check.BlockID, Ref: check.Ref, Text: check.Text, TextTree: check.TextTree, When: check.When, Branches: check.Branches,
			Subject: check.Subject, Serves: check.Serves, Version: check.Version, Repo: check.Repo, CIUnread: check.CIUnread,
			PassStands: c.ifCompared(&stands), DecidingResults: []displaymodel.DecidingResult{}, ResultCount: recordedCount(check),
		}
		deciding := decidingResults(check)
		for _, result := range check.Results {
			if _, decides := deciding[result.ID]; decides && (!c.past || len(lines[index].DecidingResults) == 0) {
				lines[index].DecidingResults = append(lines[index].DecidingResults, decidingResult(result))
			}
		}
		if c.past {
			at := asof.ElementsOf(place)(index)
			asof.LeaveOut(ctx, at+"/version", at+"/repo", at+"/pass_stands")
			if c.ofCI[index] {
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
	heads := make([]displaymodel.CheckWithHeads, len(c.checks))
	for index, check := range c.checks {
		heads[index] = displaymodel.CheckWithHeads{
			BlockID: check.BlockID, Ref: check.Ref, IssueKey: check.IssueKey, Repo: check.Repo, ArtifactID: check.ArtifactID,
			Text: check.Text, TextTree: check.TextTree, When: check.When, Surface: check.Surface, Run: check.Run,
			NegativeControl: check.NegativeControl, Serves: check.Serves, Branches: check.Branches, CICheck: check.CICheck,
			CIRepo: check.CIRepo, Subject: check.Subject, Program: check.Program, CI: check.CI, CIUnread: check.CIUnread,
			Version: check.Version, SHA256: check.SHA256, ResultCount: recordedCount(check),
			CIResults:       slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool { return !ofCIRun(result) }),
			ComparedNothing: check.ComparedNothing, PassStands: c.ifCompared(&check.PassStands),
		}
		if !c.past {
			heads[index].ComparedWith = append([]model.CheckBasis{}, check.ComparedWith...)
		}
		if c.past {
			at := asof.ElementsOf(place)(index)
			asof.LeaveOut(ctx, at+"/version", at+"/sha256", at+"/repo", at+"/compared_with", at+"/compared_nothing", at+"/pass_stands")
			if c.ofCI[index] {
				asof.LeaveOut(ctx, at+"/ci", at+"/ci_unread")
			}
		}
	}
	return heads
}

func (c IssueChecks) ifCompared(stands *displaymodel.CheckPassStands) *displaymodel.CheckPassStands {
	if c.past {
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
