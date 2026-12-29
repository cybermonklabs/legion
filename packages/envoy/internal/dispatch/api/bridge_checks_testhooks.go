//go:build testhooks

package api

import (
	"context"
	"net/http"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AfterMergeSelectionMergeOfForTest(v afterMergeSelection) mergeAnswer { return v.merge }

var ApprovedSpecSystemNamesForTest = approvedSpec.systemNames

type CheckResultDryRunForTest = checkResultDryRun

type CheckResultInputForTest = checkResultInput

var CheckResultInputRefusalForTest = checkResultInput.refusal

var CheckResultLineForTest = checkResultLine

const CheckResultReadingRunesForTest = checkResultReadingRunes

func CheckStateAtDeferredForTest(v *checkStateAt) bool { return v.deferred }

func CheckStateAtFailedCIRunIDsForTest(v *checkStateAt) []int64 { return v.failedCIRunIDs }

func CheckStateCICiForTest(v *checkStateCI) *model.CheckCI { return v.ci }

func CheckStateCICiOfForTest(v checkStateCI) *model.CheckCI { return v.ci }

func CheckStateCIFallbackForTest(v *checkStateCI) bool { return v.fallback }

type CheckStateCIForTest = checkStateCI

func CheckStateCIResultForTest(v *checkStateCI) *displaymodel.CheckResult { return v.result }

func CheckStateCIResultOfForTest(v checkStateCI) *displaymodel.CheckResult { return v.result }

type CheckStateHeadFieldsForTest struct {
	Checks       []displaymodel.CheckBlock
	CiMap        cichecks.Map
	PullRequests []checkStatePullRequest
	Repo         string
	Sha          string
}

type CheckStateHeadForTest = checkStateHead

func CheckStateHeadPullRequestsForTest(v *checkStateHead) []checkStatePullRequest {
	return v.pullRequests
}

func CheckStateHeadRepoForTest(v *checkStateHead) string { return v.repo }

func CheckStateHeadShaForTest(v *checkStateHead) string { return v.sha }

type CheckStatePRRowFieldsForTest struct {
	Number int
	Repo   string
}

type CheckStatePRRowForTest = checkStatePRRow

func CheckStatePullRequestIsFormerForTest(v *checkStatePullRequest) bool { return v.isFormer }

func CheckStatePullRequestNumberForTest(v *checkStatePullRequest) int { return v.number }

func CheckStatePullRequestRowRepoForTest(v *checkStatePullRequest) string { return v.rowRepo }

func CheckStateSubjectCurrentForTest(v *checkStateSubject) bool { return v.current }

func CheckStateSubjectHeadForTest(v *checkStateSubject) string { return v.head }

func CheckStateSubjectPullRequestsForTest(v *checkStateSubject) []checkStatePullRequest {
	return v.pullRequests
}

func CheckStateSubjectRepoForTest(v *checkStateSubject) string { return v.repo }

var CheckStateSubjectsForTest = checkStateSubjects

var CheckStatesCIAtForTest = checkStatesCIAt

func CheckStatesHooksAfterMarksForTest(v *checkStatesHooks) *func(issue string) { return &v.afterMarks }

func CheckStatesHooksAfterPartForTest(v *checkStatesHooks) *func(issue string) { return &v.afterPart }

type CheckStatesHooksFieldsForTest struct {
	AfterCompute func(issue string)
	AfterMarks   func(issue string)
}

func CheckStatesHooksWaitingForTest(v *checkStatesHooks) *func(at time.Time, ok bool) {
	return &v.waiting
}

const CheckStatesLeasePrefixForTest = checkStatesLeasePrefix

var CheckStatesListenerCIAtForTest = checkStatesListenerCIAt

func CheckStatesScheduleMinGapForTest(v *checkStatesSchedule) time.Duration { return v.minGap }

func CheckStatesSettlerDispatchForTest(v *checkStatesSettler) cievents.DispatchChecks {
	return v.dispatch
}

func CheckStatesSettlerDocsForTest(v *checkStatesSettler) *docs.API { return &v.docs }

func CheckStatesSettlerEvidenceForTest(v *checkStatesSettler) *cievents.Reader { return &v.evidence }

type CheckStatesSettlerFieldsForTest struct {
	CiRecords delivery.CIRecords
	Dispatch  cievents.DispatchChecks
	Docs      docs.API
	Evidence  cievents.Reader
	Heads     *delivery.Attributor
	Pool      *store.Pool
	StagedCI  bool
}

func CheckStatesSettlerHeadsForTest(v *checkStatesSettler) *delivery.Attributor { return v.heads }

func CheckStatesSettlerLeasesForTest(v *checkStatesSettler) duty.Leases { return v.leases }

var CheckStatesSettlerOwedIssuesForTest = (*checkStatesSettler).owedIssues

func CheckStatesSettlerPoolForTest(v *checkStatesSettler) *store.Pool { return v.pool }

var CheckStatesSettlerReadBacklogForTest = (*checkStatesSettler).readBacklog

func CheckStatesSettlerRefusedForTest(v *checkStatesSettler) *refusedIssues { return &v.refused }

func CheckStatesSettlerScheduleForTest(v *checkStatesSettler) *checkStatesSchedule {
	return &v.schedule
}

var CheckWordsMemoCheckWordsMovedForTest = (*checkWordsMemo).checkWordsMoved

type CheckWordsMemoForTest = checkWordsMemo

var CheckapplyChecksForTest = checkapplyChecks

const CiCaseAbsentForTest = ciCaseAbsent

const CiCaseFailureForTest = ciCaseFailure

const CiCaseNoHeadForTest = ciCaseNoHead

const CiCaseNotDerivedAtForTest = ciCaseNotDerivedAt

const CiCaseReadFailedForTest = ciCaseReadFailed

const CiCaseRecordUndecidedForTest = ciCaseRecordUndecided

const CiCaseUnreadableForTest = ciCaseUnreadable

func CiExpiryByPRForTest(v *ciExpiry) map[checkStatePRRow]prExpiry { return v.byPR }

func CiGateCiOKAbsentForTest(v *ciGate) map[string]bool { return v.ciOKAbsent }

type CiGateForTest = ciGate

var CiGateNoteAbsentForTest = (*ciGate).noteAbsent

type CiHeadKeyFieldsForTest struct {
	Commit string
	Repo   string
}

type CiHeadKeyForTest = ciHeadKey

var CiHeadKeyOfForTest = ciHeadKeyOf

func CiHeadReadByIDForTest(v *ciHeadRead) map[int64]*ciRun { return v.byID }

func CiHeadReadErrForTest(v *ciHeadRead) error { return v.err }

var CiListsUnheldSuiteForTest = ciListsUnheldSuite

var CiMappedResultForTest = ciMappedResult

const CiNeverSupersededForTest = ciNeverSuperseded

const CiObservedOutputRunesForTest = ciObservedOutputRunes

var CiPullsAtForTest = ciPullsAt

func CiPullsNumbersForTest(v *ciPulls) []int { return v.numbers }

func CiPullsOpenForTest(v *ciPulls) []delivery.AttributedHead { return v.open }

const CiReadDeadlineForTest = ciReadDeadline

var CiReadSettlesForTest = ciReadSettles

type CiRecordReadFieldsForTest struct {
	Held   bool
	Number int
	State  cistore.State
}

type CiRecordReadForTest = ciRecordRead

type CiRecordedHeadForTest = ciRecordedHead

var CiRecordedHeadOfForTest = ciRecordedHeadOf

var CiRecordedSelectionInputForTest = ciRecordedSelectionInput

const CiResultActorKindForTest = ciResultActorKind

const CiResultIDPrefixForTest = ciResultIDPrefix

const CiResultRoleForTest = ciResultRole

const CiRunCompletedForTest = ciRunCompleted

type CiRunFieldsForTest struct {
	Conclusion string
	HtmlURL    string
	Id         int64
	Name       string
	Status     string
	Summary    string
}

type CiRunForTest = ciRun

func CiRunNameForTest(v *ciRun) string { return v.name }

var CiSelectForTest = ciSelect

var CiSelectRecordedForTest = ciSelectRecorded

const CiSupersededPassForTest = ciSupersededPass

type CiSupersessionForTest = ciSupersession

const CiUnreadDetailRunesForTest = ciUnreadDetailRunes

var CiVerdictLineForTest = ciVerdictLine

type CiWholeReadsForTest = ciWholeReads

type ComparisonFieldsForTest struct {
	Bases    []model.CheckBasis
	Ci       map[ciHeadKey]*model.CheckCI
	Subjects []headSubject
}

type ComparisonForTest = comparison

var ComparisonReaderAfterMergeInForTest = (*comparisonReader).afterMergeIn

var ComparisonReaderLearnForTest = (*comparisonReader).learn

var ComparisonReaderMergeOnForTest = (*comparisonReader).mergeOn

var CompatibilityCurrencyForTest = compatibilityCurrency

const DeployFingerprintMaxForTest = deployFingerprintMax

var DeployImageDigestForTest = deployImageDigest

var DeployProgramForTest = deployProgram

var EqualCheckWordsForTest = equalCheckWords

var ErrEvidenceOwnersChangedForTest = errEvidenceOwnersChanged

var EventAbsenceVerifiedForTest = eventAbsenceVerified

type GateOpenHeadsFieldsForTest struct {
	Number int
	Repo   string
}

const GateReadAtHeadForTest = gateReadAtHead

var GateReaderAcceptanceAtForTest = (*GateReader).acceptanceAt

func GateReaderFaultsForTest(v *GateReader) *map[string]error { return &v.faults }

var GateReaderStoredGateHeadForTest = (*GateReader).storedGateHead

func GateReaderWorkerForTest(v *GateReader) **conflicts.Client { return &v.worker }

var GateResultsOfForTest = gateResultsOf

type GraphEdgeReadForTest = graphEdgeRead

func HeadSubjectBasisForTest(v *headSubject) model.CheckBasis { return v.basis }

type HeadSubjectFieldsForTest struct {
	Basis model.CheckBasis
	Repo  string
}

type HeadSubjectForTest = headSubject

var HoldsCheckStatesToPublishForTest = holdsCheckStatesToPublish

type IssueChecksV2ForTest = issueChecksV2

var KeepStandingResultsForTest = keepStandingResults

var LineWordsCutForTest = lineWords.cut

type LineWordsForTest = lineWords

var LineWordsKeepThroughForTest = lineWords.keepThrough

func LineWordsPunctuationForTest(v *lineWords) *string { return &v.punctuation }

const LinkedPullRequestReadsForTest = linkedPullRequestReads

var ListedWhereForTest = listedWhere

var LiveCheckBlocksForTest = liveCheckBlocks

const MaxEvidenceLockRoundsForTest = maxEvidenceLockRounds

const MaxSourceMapReadsForTest = maxSourceMapReads

type MergeAnswerFieldsForTest struct {
	Commit string
	State  mergeState
}

type MergeAnswerForTest = mergeAnswer

const MergeHeldForTest = mergeHeld

const MergeUnknownForTest = mergeUnknown

func NewCheckStateHeadForTest(f CheckStateHeadFieldsForTest) *checkStateHead {
	return &checkStateHead{checks: f.Checks, ciMap: f.CiMap, pullRequests: f.PullRequests, repo: f.Repo, sha: f.Sha}
}

func NewCheckStatePRRowForTest(f CheckStatePRRowFieldsForTest) *checkStatePRRow {
	return &checkStatePRRow{number: f.Number, repo: f.Repo}
}

func NewCheckStatesHooksForTest(f CheckStatesHooksFieldsForTest) *checkStatesHooks {
	return &checkStatesHooks{afterCompute: f.AfterCompute, afterMarks: f.AfterMarks}
}

func NewCheckStatesSettlerForTest2(f CheckStatesSettlerFieldsForTest) *checkStatesSettler {
	return &checkStatesSettler{ciRecords: f.CiRecords, dispatch: f.Dispatch, docs: f.Docs, evidence: f.Evidence, heads: f.Heads, pool: f.Pool, stagedCI: f.StagedCI}
}

func NewCiHeadKeyForTest(f CiHeadKeyFieldsForTest) *ciHeadKey {
	return &ciHeadKey{commit: f.Commit, repo: f.Repo}
}

func NewCiRecordReadForTest(f CiRecordReadFieldsForTest) *ciRecordRead {
	return &ciRecordRead{held: f.Held, number: f.Number, state: f.State}
}

func NewCiRunForTest(f CiRunFieldsForTest) *ciRun {
	return &ciRun{conclusion: f.Conclusion, htmlURL: f.HtmlURL, id: f.Id, name: f.Name, status: f.Status, summary: f.Summary}
}

func NewComparisonForTest(f ComparisonFieldsForTest) *comparison {
	return &comparison{bases: f.Bases, ci: f.Ci, subjects: f.Subjects}
}

var NewComparisonReaderForTest = newComparisonReader

func NewGateOpenHeadsForTest(f GateOpenHeadsFieldsForTest) *gateOpenHeads {
	return &gateOpenHeads{number: f.Number, repo: f.Repo}
}

func NewHeadSubjectForTest(f HeadSubjectFieldsForTest) *headSubject {
	return &headSubject{basis: f.Basis, repo: f.Repo}
}

func NewMergeAnswerForTest(f MergeAnswerFieldsForTest) *mergeAnswer {
	return &mergeAnswer{commit: f.Commit, state: f.State}
}

func NewPrExpiryForTest(f PrExpiryFieldsForTest) *prExpiry {
	return &prExpiry{earliest: f.Earliest, isFormer: f.IsFormer, latest: f.Latest, multiKey: f.MultiKey}
}

func NewResolvedCheckForTest(f ResolvedCheckFieldsForTest) *resolvedCheck {
	return &resolvedCheck{checkBlockRef: f.CheckBlockRef}
}

func NewSpecFormForTest(f SpecFormFieldsForTest) *SpecForm {
	return &SpecForm{origins: f.Origins, roots: f.Roots}
}

var OpenAPIObjectFieldsForTest = openAPIObjectFields

var OpenAPIOmitsEmptyForTest = openAPIOmitsEmpty

var ParentReadThroughOwnForTest = parentReadThroughOwn

var ParseSourceRepoForTest = parseSourceRepo

var PassAndFailCommitsForTest = passAndFailCommits

var PassStandsOfForTest = passStandsOf

const PassStandsReasonRecordUndecidedForTest = passStandsReasonRecordUndecided

var PlacedDerivedForTest = placedDerived

const PlainPunctuationForTest = plainPunctuation

var PlainWordForTest = plainWord

func PrExpiryEarliestForTest(v *prExpiry) time.Time { return v.earliest }

type PrExpiryFieldsForTest struct {
	Earliest time.Time
	IsFormer bool
	Latest   time.Time
	MultiKey bool
}

type PrExpiryForTest = prExpiry

func PrExpiryIsFormerForTest(v *prExpiry) bool { return v.isFormer }

func PrExpiryLatestForTest(v *prExpiry) time.Time { return v.latest }

func PrExpiryMultiKeyForTest(v *prExpiry) bool { return v.multiKey }

const ReasonNoPullRequestForTest = reasonNoPullRequest

const ReasonNoRepositoryForTest = reasonNoRepository

var RefusedIssuesHoldsForTest = (*refusedIssues).holds

type RepositoryAnswerForTest = repositoryAnswer

type ResolvedCheckFieldsForTest struct {
	CheckBlockRef checkBlockRef
}

func RestartOnNewOwnersForTest[T any](round func() (T, error)) (T, error) {
	return restartOnNewOwners[T](round)
}

const ResultRolesNamedMetricForTest = resultRolesNamedMetric

const ResultsReadConcurrencyForTest = resultsReadConcurrency

var SameStringSetForTest = sameStringSet

var ServerBranchWriteForTest = (*server).branchWrite

func ServerBranchesForTest(v *server) *delivery.Branches { return &v.branches }

func ServerCheckStatesHooksForTest(v *server) *checkStatesHooks { return &v.checkStatesHooks }

func ServerCheckStatesScheduleForTest(v *server) *checkStatesSchedule { return &v.checkStatesSchedule }

var ServerCiReadBoundForTest = (*server).ciReadBound

var ServerDeriveCIResultsForTest = (*server).deriveCIResults

var ServerReadCIRunsForTest = (*server).readCIRuns

func ServerRecordSpecCheckResultFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.recordSpecCheckResult
}

func ServerResultsClaimedForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.resultsClaimed
}

func ServerResultsClaimingForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.resultsClaiming
}

func ServerResultsClockForTest(v *server) *func() time.Time { return &v.resultsClock }

var ServerResultsNowForTest = (*server).resultsNow

func ServerResultsReadingThroughForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.resultsReadingThrough
}

func ServerResultsStoredForTest(v *server) *func(ctx context.Context, repo string, sha string) {
	return &v.resultsStored
}

var ServerRunCheckStatesForTest = (*server).runCheckStates

func ServerStoredHeadsReadContextForTest(v *server) *func(ctx context.Context, repo string, sha string) context.Context {
	return &v.storedHeadsReadContext
}

const SourceMapReadWaitForTest = sourceMapReadWait

const SourceMapStoreReadTimeoutForTest = sourceMapStoreReadTimeout

type SpecCheckResultInputForTest = specCheckResultInput

var SpecFormApprovedSpecTextsForTest = SpecForm.approvedSpecTexts

func SpecFormCarryBreaksFormFuncForTest(v SpecForm) func(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	return v.carryBreaksForm
}

type SpecFormFieldsForTest struct {
	Origins text.Origins
	Roots   []string
}

type SpecFormResultForTest = specFormResult

var SpecFormResultRefusingForTest = specFormResult.refusing

func SpecFormRootsForTest(v *SpecForm) []string { return v.roots }

var SubjectStateForTest = subjectState

func TaskGateResultAcceptedForTest(v *taskGateResult) bool { return v.accepted }

func TaskGateResultEvidenceHeadForTest(v *taskGateResult) string { return v.evidenceHead }

func TaskGateResultFailingForTest(v *taskGateResult) []string { return v.failing }

func TaskGateResultMissingForTest(v *taskGateResult) []workflowstore.MissingEvidence {
	return v.missing
}

var TaskGateResultOfForTest = taskGateResultOf

var ValidDeliveryForTest = validDelivery

var ValidDeployFingerprintForTest = validDeployFingerprint

var ValidDeployGenerationForTest = validDeployGeneration

var ValidMessageUrgencyForTest = validMessageUrgency

var ValidSpecCheckResultInputForTest = validSpecCheckResultInput
