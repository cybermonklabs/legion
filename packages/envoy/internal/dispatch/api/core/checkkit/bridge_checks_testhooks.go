//go:build testhooks

package checkkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AfterMergeSelectionMergeOfForTest(v afterMergeSelection) mergeAnswer { return v.merge }

type CheckResultInputForTest = CheckResultInput

var CheckResultInputRefusalForTest = CheckResultInput.Refusal

const CheckResultReadingRunesForTest = CheckResultReadingRunes

func CheckStateCICiForTest(v *CheckStateCI) *model.CheckCI { return v.Ci }

func CheckStateCICiOfForTest(v CheckStateCI) *model.CheckCI { return v.Ci }

func CheckStateCIFallbackForTest(v *CheckStateCI) bool { return v.Fallback }

type CheckStateCIForTest = CheckStateCI

func CheckStateCIResultForTest(v *CheckStateCI) *displaymodel.CheckResult { return v.Result }

func CheckStateCIResultOfForTest(v CheckStateCI) *displaymodel.CheckResult { return v.Result }

type CheckStateHeadForTest = CheckStateHead

func CheckStateHeadPullRequestsForTest(v *CheckStateHead) []checkStatePullRequest {
	return v.PullRequests
}

func CheckStateHeadRepoForTest(v *CheckStateHead) string { return v.Repo }

func CheckStateHeadShaForTest(v *CheckStateHead) string { return v.Sha }

func CheckStatePullRequestIsFormerForTest(v *checkStatePullRequest) bool { return v.IsFormer }

func CheckStatePullRequestNumberForTest(v *checkStatePullRequest) int { return v.Number }

func CheckStatePullRequestRowRepoForTest(v *checkStatePullRequest) string { return v.RowRepo }

func CheckStateSubjectCurrentForTest(v *CheckStateSubject) bool { return v.Current }

var CheckStateSubjectsForTest = CheckStateSubjects

var CheckWordsMemoCheckWordsMovedForTest = (*CheckWordsMemo).checkWordsMoved

type CheckWordsMemoForTest = CheckWordsMemo

var CheckapplyChecksForTest = CheckapplyChecks

const CiCaseAbsentForTest = CiCaseAbsent

const CiCaseNoHeadForTest = ciCaseNoHead

const CiCaseNotDerivedAtForTest = ciCaseNotDerivedAt

const CiCaseReadFailedForTest = CiCaseReadFailed

const CiCaseRecordUndecidedForTest = ciCaseRecordUndecided

const CiCaseUnreadableForTest = ciCaseUnreadable

func CiGateCiOKAbsentForTest(v *CiGate) map[string]bool { return v.CiOKAbsent }

type CiGateForTest = CiGate

var CiGateNoteAbsentForTest = (*CiGate).noteAbsent

type CiHeadKeyForTest = CiHeadKey

var CiHeadKeyOfForTest = ciHeadKeyOf

var CiListsUnheldSuiteForTest = ciListsUnheldSuite

var CiMappedResultForTest = ciMappedResult

const CiNeverSupersededForTest = CiNeverSuperseded

const CiObservedOutputRunesForTest = CiObservedOutputRunes

var CiPullsAtForTest = ciPullsAt

func CiPullsNumbersForTest(v *ciPulls) []int { return v.numbers }

func CiPullsOpenForTest(v *ciPulls) []delivery.AttributedHead { return v.open }

const CiReadDeadlineForTest = CiReadDeadline

type CiRecordReadForTest = CiRecordRead

type CiRecordedHeadForTest = ciRecordedHead

var CiRecordedHeadOfForTest = CiRecordedHeadOf

var CiRecordedSelectionInputForTest = CiRecordedSelectionInput

const CiResultActorKindForTest = ciResultActorKind

const CiRunCompletedForTest = CiRunCompleted

var CiSelectForTest = CiSelect

var CiSelectRecordedForTest = CiSelectRecorded

const CiSupersededPassForTest = ciSupersededPass

type CiSupersessionForTest = ciSupersession

const CiUnreadDetailRunesForTest = CiUnreadDetailRunes

var CiVerdictLineForTest = ciVerdictLine

type ComparisonFieldsForTest struct {
	Bases    []model.CheckBasis
	Ci       map[CiHeadKey]*model.CheckCI
	Subjects []headSubject
}

type ComparisonForTest = comparison

var ComparisonReaderAfterMergeInForTest = (*ComparisonReader).afterMergeIn

var ComparisonReaderLearnForTest = (*ComparisonReader).Learn

func ComparisonReaderHeadCIForTest(reader *ComparisonReader, check, repo, sha string) *model.CheckCI {
	return reader.HeadCI[check][ciHeadKeyOf(repo, sha)]
}

func ServerNamedBasisHeadsFaultForTest(s *Server) *func() error {
	return &s.Hooks.NamedBasisHeadsFault
}

func CiRecordHeadsOfForTest(ctx context.Context, head delivery.NewestHead, scope string, check displaymodel.CheckBlock) (delivery.NewestHead, error) {
	heads := ciRecordHeads{reader: &ComparisonReader{}, rowsRead: true}
	selected, err := heads.of(ctx, head, scope, check)
	return selected.NewestHead, err
}

var EqualCheckWordsForTest = EqualCheckWords

var EventAbsenceVerifiedForTest = EventAbsenceVerified

func HeadSubjectBasisForTest(v *headSubject) model.CheckBasis { return v.basis }

type HeadSubjectForTest = headSubject

var KeepStandingResultsForTest = keepStandingResults

var LineWordsCutForTest = LineWords.Cut

type LineWordsForTest = LineWords

var LineWordsKeepThroughForTest = LineWords.KeepThrough

func LineWordsPunctuationForTest(v *LineWords) *string { return &v.punctuation }

var LiveCheckBlocksForTest = LiveCheckBlocks

type MergeAnswerFieldsForTest struct {
	Commit string
	State  mergeState
}

type MergeAnswerForTest = mergeAnswer

const MergeHeldForTest = mergeHeld

const MergeUnknownForTest = mergeUnknown

func NewCiHeadKeyForTest(f core.CiHeadKeyFieldsForTest) *CiHeadKey {
	return &CiHeadKey{commit: f.Commit, repo: f.Repo}
}

func NewCiRecordReadForTest(f core.CiRecordReadFieldsForTest) *CiRecordRead {
	return &CiRecordRead{Held: f.Held, Number: f.Number, State: f.State}
}

func NewComparisonForTest(f ComparisonFieldsForTest) *comparison {
	return &comparison{bases: f.Bases, ci: f.Ci, subjects: f.Subjects}
}

func NewGateOpenHeadsForTest(f core.GateOpenHeadsFieldsForTest) *GateOpenHeads {
	return &GateOpenHeads{Number: f.Number, Repo: f.Repo}
}

func NewHeadSubjectForTest(f core.HeadSubjectFieldsForTest) *headSubject {
	return &headSubject{basis: f.Basis, repo: f.Repo}
}

func NewMergeAnswerForTest(f MergeAnswerFieldsForTest) *mergeAnswer {
	return &mergeAnswer{commit: f.Commit, state: f.State}
}

var ParentReadThroughOwnForTest = ParentReadThroughOwn

var ParseSourceRepoForTest = ParseSourceRepo

var PassAndFailCommitsForTest = PassAndFailCommits

var PassStandsOfForTest = passStandsOf

const PassStandsReasonRecordUndecidedForTest = PassStandsReasonRecordUndecided

const PlainPunctuationForTest = PlainPunctuation

var PlainWordForTest = plainWord

const CommitPullReadConcurrencyForTest = commitPullReadConcurrency

var SubjectStateForTest = SubjectState

var VerifiedCIRecordForTest = verifiedCIRecord

func PreparedCloseChecksForTest(ctx context.Context, q core.Queryer, artifactID, markdown string, version int) ([]displaymodel.CheckBlock, error) {
	return ProjectedCheckBlocks(ctx, q, &IssueStateVerification{Artifact: artifactID, Markdown: markdown, Version: version}, nil)
}

// ReadCheckAtHeadForTest derives the CI result and its standing at the named pull request head.
func ReadCheckAtHeadForTest(ctx context.Context, s *core.Server, issue, head string, check displaymodel.CheckBlock, claims *GateOpenHeads, gate *CiGate) (displaymodel.CheckBlock, int, error) {
	checks := []displaymodel.CheckBlock{check}
	reader := NewComparisonReader(s, head, false, map[string]core.RepositoryAnswer{})
	reader.gateHeads = claims
	reader.Learn(ctx, checks)
	answers, err := Of(s).DeriveCIResults(ctx, reader, issue, checks, gate)
	if err != nil {
		return checks[0], 0, err
	}
	reader.HeadCI = answers
	_, err = reader.Answer(ctx, &checks[0])
	return checks[0], len(answers[check.BlockID]), err
}
