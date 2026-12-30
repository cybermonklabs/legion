//go:build testhooks

package core

import (
	"context"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AfterMergeSelectionMergeOfForTest(v afterMergeSelection) mergeAnswer { return v.merge }

var ApprovedSpecSystemNamesForTest = approvedSpec.systemNames

type CheckResultInputForTest = CheckResultInput

var CheckResultInputRefusalForTest = CheckResultInput.Refusal

const CheckResultReadingRunesForTest = CheckResultReadingRunes

func CheckStateCICiForTest(v *CheckStateCI) *model.CheckCI { return v.Ci }

func CheckStateCICiOfForTest(v CheckStateCI) *model.CheckCI { return v.Ci }

func CheckStateCIFallbackForTest(v *CheckStateCI) bool { return v.Fallback }

type CheckStateCIForTest = CheckStateCI

func CheckStateCIResultForTest(v *CheckStateCI) *displaymodel.CheckResult { return v.Result }

func CheckStateCIResultOfForTest(v CheckStateCI) *displaymodel.CheckResult { return v.Result }

type CheckStateHeadFieldsForTest struct {
	Checks       []displaymodel.CheckBlock
	CiMap        cichecks.Map
	PullRequests []checkStatePullRequest
	Repo         string
	Sha          string
}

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

func CheckStateSubjectHeadForTest(v *CheckStateSubject) string { return v.Head }

func CheckStateSubjectPullRequestsForTest(v *CheckStateSubject) []checkStatePullRequest {
	return v.PullRequests
}

func CheckStateSubjectRepoForTest(v *CheckStateSubject) string { return v.Repo }

var CheckStateSubjectsForTest = CheckStateSubjects

func CheckStatesHooksAfterMarksForTest(v *CheckStatesHooks) *func(issue string) { return &v.AfterMarks }

func CheckStatesHooksAfterPartForTest(v *CheckStatesHooks) *func(issue string) { return &v.AfterPart }

type CheckStatesHooksFieldsForTest struct {
	AfterCompute func(issue string)
	AfterMarks   func(issue string)
}

func CheckStatesHooksWaitingForTest(v *CheckStatesHooks) *func(at time.Time, ok bool) {
	return &v.Waiting
}

func CheckStatesScheduleMinGapForTest(v *CheckStatesSchedule) time.Duration { return v.MinGap }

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

type CiHeadKeyFieldsForTest struct {
	Commit string
	Repo   string
}

type CiHeadKeyForTest = ciHeadKey

var CiHeadKeyOfForTest = ciHeadKeyOf

func CiHeadReadByIDForTest(v *ciHeadRead) map[int64]*CiRun { return v.byID }

func CiHeadReadErrForTest(v *ciHeadRead) error { return v.err }

var CiListsUnheldSuiteForTest = ciListsUnheldSuite

var CiMappedResultForTest = ciMappedResult

const CiNeverSupersededForTest = CiNeverSuperseded

const CiObservedOutputRunesForTest = CiObservedOutputRunes

var CiPullsAtForTest = ciPullsAt

func CiPullsNumbersForTest(v *ciPulls) []int { return v.numbers }

func CiPullsOpenForTest(v *ciPulls) []delivery.AttributedHead { return v.open }

const CiReadDeadlineForTest = CiReadDeadline

type CiRecordReadFieldsForTest struct {
	Held   bool
	Number int
	State  cistore.State
}

type CiRecordReadForTest = ciRecordRead

type CiRecordedHeadForTest = ciRecordedHead

var CiRecordedHeadOfForTest = CiRecordedHeadOf

var CiRecordedSelectionInputForTest = CiRecordedSelectionInput

const CiResultActorKindForTest = ciResultActorKind

const CiResultIDPrefixForTest = CiResultIDPrefix

const CiResultRoleForTest = ciResultRole

const CiRunCompletedForTest = CiRunCompleted

type CiRunFieldsForTest struct {
	Conclusion string
	HtmlURL    string
	Id         int64
	Name       string
	Status     string
	Summary    string
}

type CiRunForTest = CiRun

func CiRunNameForTest(v *CiRun) string { return v.name }

var CiSelectForTest = CiSelect

var CiSelectRecordedForTest = CiSelectRecorded

const CiSupersededPassForTest = ciSupersededPass

type CiSupersessionForTest = ciSupersession

const CiUnreadDetailRunesForTest = CiUnreadDetailRunes

var CiVerdictLineForTest = ciVerdictLine

type ComparisonFieldsForTest struct {
	Bases    []model.CheckBasis
	Ci       map[ciHeadKey]*model.CheckCI
	Subjects []headSubject
}

type ComparisonForTest = comparison

var ComparisonReaderAfterMergeInForTest = (*ComparisonReader).afterMergeIn

var ComparisonReaderLearnForTest = (*ComparisonReader).learn

var ComparisonReaderMergeOnForTest = (*ComparisonReader).mergeOn

var EqualCheckWordsForTest = EqualCheckWords

var EventAbsenceVerifiedForTest = EventAbsenceVerified

type GateOpenHeadsFieldsForTest struct {
	Number int
	Repo   string
}

type GraphEdgeReadForTest = GraphEdgeRead

func HeadSubjectBasisForTest(v *headSubject) model.CheckBasis { return v.basis }

type HeadSubjectFieldsForTest struct {
	Basis model.CheckBasis
	Repo  string
}

type HeadSubjectForTest = headSubject

var KeepStandingResultsForTest = keepStandingResults

var LineWordsCutForTest = LineWords.Cut

type LineWordsForTest = LineWords

var LineWordsKeepThroughForTest = LineWords.KeepThrough

func LineWordsPunctuationForTest(v *LineWords) *string { return &v.punctuation }

var ListedWhereForTest = listedWhere

var LiveCheckBlocksForTest = LiveCheckBlocks

type MergeAnswerFieldsForTest struct {
	Commit string
	State  mergeState
}

type MergeAnswerForTest = mergeAnswer

const MergeHeldForTest = mergeHeld

const MergeUnknownForTest = mergeUnknown

func NewCheckStateHeadForTest(f CheckStateHeadFieldsForTest) *CheckStateHead {
	return &CheckStateHead{Checks: f.Checks, CiMap: f.CiMap, PullRequests: f.PullRequests, Repo: f.Repo, Sha: f.Sha}
}

func NewCheckStatesHooksForTest(f CheckStatesHooksFieldsForTest) *CheckStatesHooks {
	return &CheckStatesHooks{AfterCompute: f.AfterCompute, AfterMarks: f.AfterMarks}
}

func NewCiHeadKeyForTest(f CiHeadKeyFieldsForTest) *ciHeadKey {
	return &ciHeadKey{commit: f.Commit, repo: f.Repo}
}

func NewCiRecordReadForTest(f CiRecordReadFieldsForTest) *ciRecordRead {
	return &ciRecordRead{Held: f.Held, Number: f.Number, State: f.State}
}

func NewCiRunForTest(f CiRunFieldsForTest) *CiRun {
	return &CiRun{conclusion: f.Conclusion, htmlURL: f.HtmlURL, id: f.Id, name: f.Name, status: f.Status, summary: f.Summary}
}

func NewComparisonForTest(f ComparisonFieldsForTest) *comparison {
	return &comparison{bases: f.Bases, ci: f.Ci, subjects: f.Subjects}
}

func NewGateOpenHeadsForTest(f GateOpenHeadsFieldsForTest) *GateOpenHeads {
	return &GateOpenHeads{Number: f.Number, Repo: f.Repo}
}

func NewHeadSubjectForTest(f HeadSubjectFieldsForTest) *headSubject {
	return &headSubject{basis: f.Basis, repo: f.Repo}
}

func NewMergeAnswerForTest(f MergeAnswerFieldsForTest) *mergeAnswer {
	return &mergeAnswer{commit: f.Commit, state: f.State}
}

func NewSpecFormForTest(f SpecFormFieldsForTest) *SpecForm {
	return &SpecForm{Origins: f.Origins, Roots: f.Roots}
}

var ParentReadThroughOwnForTest = ParentReadThroughOwn

var ParseSourceRepoForTest = ParseSourceRepo

var PassAndFailCommitsForTest = PassAndFailCommits

var PassStandsOfForTest = passStandsOf

const PassStandsReasonRecordUndecidedForTest = PassStandsReasonRecordUndecided

const PlainPunctuationForTest = PlainPunctuation

var PlainWordForTest = plainWord

type RepositoryAnswerForTest = RepositoryAnswer

const ResultsReadConcurrencyForTest = resultsReadConcurrency

var SpecFormApprovedSpecTextsForTest = SpecForm.approvedSpecTexts

func SpecFormCarryBreaksFormFuncForTest(v SpecForm) func(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	return v.CarryBreaksForm
}

type SpecFormFieldsForTest struct {
	Origins text.Origins
	Roots   []string
}

type SpecFormResultForTest = specFormResult

var SpecFormResultRefusingForTest = specFormResult.refusing

func SpecFormRootsForTest(v *SpecForm) []string { return v.Roots }

var SubjectStateForTest = SubjectState

var ValidDeliveryForTest = ValidDelivery

var ValidMessageUrgencyForTest = validMessageUrgency

const ResultsCallPoolSizeForTest = resultsCallPoolSize

func TakeResultsCallForTest(s *Server, ctx context.Context) (func(), error) {
	return s.resultsCalls().take(ctx)
}

func ComparisonAnswerMetIssueRepositoryCauseForTest(ctx context.Context, reader *ComparisonReader, check *displaymodel.CheckBlock, issue string) (bool, error) {
	var err error
	causes := reader.capture(func() { err = reader.answer(ctx, check) })
	want := causeKey{dependency: dependencyIssueRepository, issue: issue}
	for _, cause := range causes {
		if cause.key == want {
			return true, err
		}
	}
	return false, err
}

var ReadCloseCheckInputsForTest = (*Server).readCloseCheckInputs

var CloseCheckInputsEqualForTest = closeCheckInputs.equal

var VerificationDocumentOfReadQueryForTest = verificationDocumentOfReadQuery
