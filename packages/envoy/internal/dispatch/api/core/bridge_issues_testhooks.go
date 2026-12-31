//go:build testhooks

package core

import (
	"context"

	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ActorDecodeCacheForTest = ActorDecodeCache

var AnswerCIForTest = answerCI

var ArtifactVersionsStatementForTest = artifactVersionsStatement

var AttachmentDispositionForTest = attachmentDisposition

var BacklogMoveLateralForTest = BacklogMoveLateral

var BuildRouteRosterForTest = buildRouteRoster

var CandidateSnippetForTest = candidateSnippet

var CardWaitingForTest = cardWaiting

var CarriesLegionForTest = carriesLegion

var ChangedAfterCursorForTest = changedAfterCursor

const ChangedAfterSinceWaitForTest = changedAfterSinceWait

type CheckStateFormerForTest = checkStateFormer

type CheckStateOpenPullFieldsForTest struct {
	Number  int
	Repo    string
	RowRepo string
}

type CheckStateOpenPullForTest = checkStateOpenPull

type CiFallbackAskFieldsForTest struct {
	Key ciSupersessionKey
}

type CiFallbackAskForTest = ciFallbackAsk

type CiFallbackMarkForTest = ciFallbackMark

type CiRecordAnswerFieldsForTest struct {
	Held  bool
	State cistore.State
}

type CiRecordAnswerForTest = ciRecordAnswer

type CiRecordKeyFieldsForTest struct {
	Number string
	Repo   string
	Sha    string
}

type CiRecordKeyForTest = ciRecordKey

type CiSupersessionKeyFieldsForTest struct {
	Artifact string
	Block    string
	Repo     string
	Sha      string
}

type ClaimAnswerForTest = ClaimAnswer

var ClaimBlockedByForTest = ClaimBlockedBy

var CloneActorForTest = cloneActor

type CloseAnswersFieldsForTest struct {
	Merges map[mergeRow]mergeRefresh
}

type CloseBlockFieldsForTest struct {
	Code apicode.Code
	Keys []string
}

type CloseCIFieldsForTest struct {
	Bucket   bool
	Formers  map[checkStateOpenPull][]checkStateFormer
	MapRepos map[string]bool
	Maps     []byte
	Marks    map[ciFallbackAsk][]ciFallbackMark
}

func CloseCIMapsForTest(v *closeCI) []byte { return v.maps }

func CloseCIRecordsForTest(v *closeCI) *cievents.HeadRecords { return &v.records }

func CloseCheckReadCopiesForTest(v *CloseCheckRead) closeCopies { return v.copies }

type CloseCheckReadFieldsForTest struct {
	Authorize CloseAuthority
	Copies    closeCopies
	Run       *closeRun
}

var CloseCheckReadRemoteForTest = (*CloseCheckRead).remote

func CloseCheckReadRunForTest(v *CloseCheckRead) **closeRun { return &v.run }

var CloseCheckReasonForTest = closeCheckReason

type CloseCopiesFieldsForTest struct {
	Holds map[[3]string]delivery.HoldAnswer
}

var CloseCopiesOfForTest = closeCopiesOf

func CloseInputsRowApprovalRequiredForTest(v *closeInputsRow) bool { return v.approvalRequired }

type CloseKeySetForTest = closeKeySet

func CloseKeySetLandingsForTest(v *closeKeySet) map[delivery.CloseLandingQuery]bool {
	return v.landings
}

var CloseKeySetMergeForTest = (*closeKeySet).merge

var CloseKeySetSizeForTest = closeKeySet.size

var CloseMissesAnyForTest = closeMisses.any

func CloseMissesBranchesForTest(v *closeMisses) []delivery.CloseBranchQuery { return v.branches }

type CloseMissesFieldsForTest struct {
	Holds []delivery.CloseHoldQuery
}

type CloseMissesForTest = closeMisses

func CloseMissesHoldsForTest(v *closeMisses) []delivery.CloseHoldQuery { return v.holds }

func CloseMissesKeysForTest(v *closeMisses) *closeKeySet { return &v.keys }

func CloseMissesMergedForTest(v *closeMisses) []delivery.CloseMergedQuery { return v.merged }

func CloseMissesOtherForTest(v *closeMisses) *bool { return &v.other }

var CloseMissesStrictForTest = closeMisses.strict

// CloseDeploySampleForTest is what the read of a close holds of one repository's deploys.
type CloseDeploySampleForTest struct {
	Held, Implicit bool
	Deploys        []model.Deploy
}

func closeDeploySampleForTest(reads closeDeployReads, repo string) CloseDeploySampleForTest {
	read, held := reads[repo]
	return CloseDeploySampleForTest{Held: held, Implicit: read.implicit, Deploys: read.before}
}

func CloseDeploysForTest(read *CloseCheckRead, repo string) CloseDeploySampleForTest {
	return closeDeploySampleForTest(read.Deploys, repo)
}

// CloseReadOfDeploysForTest is a passing close check read that holds samples by repository, where a
// sample that is not implicit names the program of each of its deploys.
func CloseReadOfDeploysForTest(samples map[string]CloseDeploySampleForTest) *CloseCheckRead {
	deploys := make(closeDeployReads, len(samples))
	for repo, sample := range samples {
		read := closeDeployRead{implicit: sample.Implicit, before: sample.Deploys}
		if !sample.Implicit {
			for _, deploy := range sample.Deploys {
				read.programs = append(read.programs, deploy.Program)
			}
		}
		deploys[repo] = read
	}
	return &CloseCheckRead{Deploys: deploys}
}

const CloseOutcomeAlreadyClosedForTest = closeOutcomeAlreadyClosed

type CloseRemoteFieldsForTest struct {
	BranchRows       map[delivery.CloseBranchQuery]bool
	HoldRows         map[[3]string]delivery.HoldAnswer
	Holds            map[[3]string]delivery.HoldAnswer
	Observed         map[delivery.CloseBranchQuery]delivery.BranchAnswer
	Predicates       map[[2]string]predicateAnswer
	Records          map[ciRecordKey]ciRecordAnswer
	Refreshed        map[mergeRow]bool
	StorageOnly      bool
	UnstoredBranches map[[3]string]delivery.BranchAnswer
	UnstoredMerges   map[mergeRow]bool
}

type CloseRemoteForTest = closeRemote

type CloseRequestFieldsForTest struct {
	CloseAnswers *closeAnswers
}

var CloseRequestFlushWholeReadsForTest = (*closeRequest).flushWholeReads

var CloseRequestKeepPullsForTest = (*closeRequest).keepPulls

var CloseRequestMergeOutcomesForTest = (*closeRequest).mergeOutcomes

var CloseRequestOfForTest = closeRequestOf

var CloseRequestPendingWholeReadsForTest = (*closeRequest).pendingWholeReads

var CloseRequestPullsAtForTest = (*closeRequest).pullsAt

func CloseRunAnswersForTest(v *closeRun) map[string]string { return v.answers }

type CloseRunFieldsForTest struct {
	Live *liveFacts
}

func CloseRunKeysForTest(v *closeRun) *closeKeySet { return &v.keys }

func CloseRunLiveForTest(v *closeRun) **liveFacts { return &v.live }

var CloseRunQueriesForTest = (*closeRun).queries

type CloseStatementFieldsForTest struct {
	Snapshot delivery.CloseSnapshot
}

func CloseViewDeploysForTest(v *closeView) map[string]currentDeploysAnswer { return v.deploys }

var CloseViewFactsOfForTest = (*closeView).factsOf

type CloseViewFieldsForTest struct {
	Asked          closeKeySet
	CloseStatement closeStatement
}

type CloseViewForTest = closeView

func CloseViewInputsForTest(v *closeView) *closeInputsRow { return &v.inputs }

var CloseViewInputsOfForTest = closeView.inputsOf

func CloseViewStoredForTest(v *closeView) **closeCI { return &v.stored }

func CommitPullsAnswerErrForTest(v *commitPullsAnswer) error { return v.err }

type CommitPullsAnswerFieldsForTest struct {
	Pulls delivery.CommitPulls
}

func CommitPullsAnswerPullsForTest(v *commitPullsAnswer) delivery.CommitPulls { return v.pulls }

var ComparisonReaderLandingOfForTest = (*ComparisonReader).landingOf

type ComponentsScanForTest = ComponentsScan

var ComponentsScanResolveForTest = ComponentsScan.Resolve

var ComponentsScanTargetsForTest = (*ComponentsScan).Targets

const ControllerRoleNameForTest = ControllerRoleName

type CreateAgentTokenResponseForTest = CreateAgentTokenResponse

type CreateIssueInputForTest = CreateIssueInput

func CreateIssueInputWaitsForTest(v *CreateIssueInput) IssueWaitsInput { return v.waits }

func CurrentDeploysAnswerDeploysForTest(v *currentDeploysAnswer) []model.Deploy {
	return v.deploys
}

func CurrentDeploysAnswerErrForTest(v *currentDeploysAnswer) error { return v.err }

var DedupeTrimmedKeysForTest = dedupeTrimmedKeys

var DeliveryComponentKeyForTest = deliveryComponentKey

func DeliveryIssueComponentsForTest(v *deliveryIssue) []string { return v.components }

type DocumentSummaryForTest = DocumentSummary

const DuplicateCandidateLimitForTest = DuplicateCandidateLimit

const DuplicateGateTimeoutForTest = duplicateGateTimeout

const DuplicateMinTermsForTest = duplicateMinTerms

const DuplicateTitleWordsSQLForTest = duplicateTitleWordsSQL

var ErrCloseFactMissingForTest = errCloseFactMissing

var ErrListenerSilenceForTest = errListenerSilence

var EventPayloadJSONForTest = eventPayloadJSON

func GithubExternalLinkLockKeyForTest(v *githubExternalLink) string { return v.lockKey }

var GithubLinkFormsForTest = githubLinkForms

const GroupDoneForTest = GroupDone

type GroupForTest = group

const GroupInWorkForTest = groupInWork

const GroupNotStartedForTest = groupNotStarted

func FootnotesCalledInForTest[K comparable](parse footnoteParse, texts map[K]DrawnText) map[K]BlockTreeSource {
	return footnotesCalledIn(parse, texts)
}

var HoldClosedIssueForTest = holdClosedIssue

type HolderLivenessFieldsForTest struct {
	Fetched bool
	Holder  *envoy.Session
}

const IssueAdvancesColumnsForTest = IssueAdvancesColumns

var IssueAdvancesTermsAtCutForTest = issueAdvancesTermsAtCut

var IssueAdvancesTermsForTest = IssueAdvancesTerms

const IssueArtifactsStatementForTest = IssueArtifactsStatement

type IssueCloseActorForTest = issueCloseActor

type IssueCommentFieldsForTest struct {
	Author model.Actor
	Words  func(before model.Issue) string
}

var IssueComponentsTermsAtCutForTest = IssueComponentsTermsAtCut

var IssueCrossParentSQLForTest = issueCrossParentSQL

type IssueDetailForTest = IssueDetail

const IssueExternalLinksStatementForTest = IssueExternalLinksStatement

func IssueFactRowsRowsForTest(v *IssueFactRows) []int32 { return v.rows }

type IssueListItemV2ForTest = issueListItemV2

const IssueListOpenFilterForTest = IssueListOpenFilter

var IssueListOrderForTest = IssueListOrder

type IssueListRowV2ForTest = issueListRowV2

func IssueListRowV2IssueSummaryRowForTest(v *issueListRowV2) *IssueSummaryRow {
	return &v.IssueSummaryRow
}

func IssueListRowV2LastEventIDForTest(v *issueListRowV2) **int64 { return &v.lastEventID }

var IssueListRowV2ResolveForTest = (*issueListRowV2).resolve

var IssueMovedJoinForTest = IssueMovedJoin

var IssueProgressLateralAtCutForTest = IssueProgressLateralAtCut

type IssuePullRequestForTest = IssuePullRequest

var IssueRowSelectForTest = issueRowSelect

const IssueRunPartForTest = IssueRunPart

var IssueStatusCaseForTest = IssueStatusCase

var IssueSummaryColumnsForTest = IssueSummaryColumns

var ReadFootnoteParseForTest = readFootnoteParse

type IssueSummaryDocumentForTest = IssueSummaryDocument

type IssueSummaryForTest = IssueSummary

type IssueSummaryRowForTest = IssueSummaryRow

func IssueSummaryRowIssueForTest(v *IssueSummaryRow) *displaymodel.IssueSummary { return &v.Issue }

var IssueSummaryRowResolveWithForTest = (*IssueSummaryRow).ResolveWith

var IssueSummaryRowTargetsForTest = (*IssueSummaryRow).Targets

func IssueWaitsInputTargetsForTest(v *IssueWaitsInput) []string { return v.targets }

type IssueWriteCallFieldsForTest struct {
	AdviceRoute string
	Comment     *IssueComment
	Fields      UpdateIssueInput
	Key         string
	Outliving   context.Context
	Writer      IssueWriter
}

func IssueWriteResultAppendedForTest(v *IssueWriteResult) []*model.Event { return v.Appended }

func IssueWriteResultIssueForTest(v *IssueWriteResult) model.Issue { return v.Issue }

func IssueWriteResultPreviousLastSeqForTest(v *IssueWriteResult) int { return v.PreviousLastSeq }

func IssueWriteResultWroteForTest(v *IssueWriteResult) bool { return v.Wrote }

type IssueWriterFieldsForTest struct {
	Actor model.Actor
}

type JudgementFieldsForTest struct {
	Holder *model.IssueClaim
	Live   holderLiveness
}

type JudgementForTest = Judgement

const KeptRefusalTextForTest = keptRefusalText

var LabelFilterLimitForTest = LabelFilterLimit

var LabelFoldMapForTest = LabelFoldMap

var LabelKeyForTest = LabelKey

var LatestArtifactVersionsStatementForTest = latestArtifactVersionsStatement

type LegionBoardIssueFieldsForTest struct {
	Key   string
	State legion.IssueState
}

var LegionBoardPopulationCardForTest = (*legionBoardPopulation).card

type LegionBoardPopulationForTest = legionBoardPopulation

var LegionIssueStateOfForTest = legionIssueStateOf

var LiveFactsApplyClosedPullForTest = (*liveFacts).applyClosedPull

func LiveFactsBranchRowsForTest(v *liveFacts) map[delivery.CloseBranchQuery]bool { return v.branchRows }

type LiveFactsFieldsForTest struct {
	ReadOnly bool
	Server   *Server
}

var LiveFactsFillOnBranchForTest = (*liveFacts).fillOnBranch

var LiveFactsMarkRefusedPullsUnreadForTest = (*liveFacts).markRefusedPullsUnread

var LiveFactsReadMissedCIForTest = (*liveFacts).readMissedCI

var LiveFactsRequestOfForTest = (*liveFacts).requestOf

type LogPageForTest[T any] = LogPage[T]

const MergeLandingsForTest = mergeLandings

const MergeLookupFailedForTest = mergeLookupFailed

type MergeOutcomeForTest = mergeOutcome

type MergeRefreshFieldsForTest struct {
	Outcome mergeOutcome
}

type MergeRefreshForTest = mergeRefresh

type MergeRowForTest = mergeRow

var MergeRowOfForTest = mergeRowOf

const MergeStoredForTest = mergeStored

const MergeUnstoredForTest = mergeUnstored

type MissedCIFieldsForTest struct {
	Attributed []delivery.AttributedHead
	Proved     []provedCI
}

type MissedCIForTest = missedCI

var NameTreeKindsForTest = nameTreeKinds

func NewCheckStateOpenPullForTest(f CheckStateOpenPullFieldsForTest) *checkStateOpenPull {
	return &checkStateOpenPull{number: f.Number, repo: f.Repo, rowRepo: f.RowRepo}
}

func NewCiFallbackAskForTest(f CiFallbackAskFieldsForTest) *ciFallbackAsk {
	return &ciFallbackAsk{key: f.Key}
}

func NewCiRecordAnswerForTest(f CiRecordAnswerFieldsForTest) *ciRecordAnswer {
	return &ciRecordAnswer{held: f.Held, state: f.State}
}

func NewCiRecordKeyForTest(f CiRecordKeyFieldsForTest) *ciRecordKey {
	return &ciRecordKey{number: f.Number, repo: f.Repo, sha: f.Sha}
}

func NewCiSupersessionKeyForTest(f CiSupersessionKeyFieldsForTest) *ciSupersessionKey {
	return &ciSupersessionKey{artifact: f.Artifact, block: f.Block, repo: f.Repo, sha: f.Sha}
}

func NewCloseAnswersForTest(f CloseAnswersFieldsForTest) *closeAnswers {
	return &closeAnswers{merges: f.Merges}
}

func NewCloseBlockForTest(f CloseBlockFieldsForTest) *CloseBlock {
	return &CloseBlock{code: f.Code, keys: f.Keys}
}

func NewCloseCIForTest(f CloseCIFieldsForTest) *closeCI {
	return &closeCI{bucket: f.Bucket, formers: f.Formers, mapRepos: f.MapRepos, maps: f.Maps, marks: f.Marks}
}

func NewCloseCheckReadForTest(f CloseCheckReadFieldsForTest) *CloseCheckRead {
	return &CloseCheckRead{authorize: f.Authorize, copies: f.Copies, run: f.Run}
}

func HoldReadAnswerForTest(read holdRead) delivery.HoldAnswer { return read.answer }

func holdReadsForTest(answers map[[3]string]delivery.HoldAnswer) map[[3]string]holdRead {
	reads := make(map[[3]string]holdRead, len(answers))
	for pair, answer := range answers {
		reads[pair] = holdRead{answer: answer}
	}
	return reads
}

func NewCloseCopiesForTest(f CloseCopiesFieldsForTest) *closeCopies {
	return &closeCopies{holds: holdReadsForTest(f.Holds)}
}

func NewCloseMissesForTest(f CloseMissesFieldsForTest) *closeMisses {
	return &closeMisses{holds: f.Holds}
}

func NewCloseRemoteForTest(f CloseRemoteFieldsForTest) *closeRemote {
	return &closeRemote{branchRows: f.BranchRows, holdRows: f.HoldRows, holds: holdReadsForTest(f.Holds), observed: f.Observed, predicates: f.Predicates, records: f.Records, refreshed: f.Refreshed, storageOnly: f.StorageOnly, unstoredBranches: f.UnstoredBranches, unstoredMerges: f.UnstoredMerges}
}

func NewCloseRequestForTest(f CloseRequestFieldsForTest) *closeRequest {
	return &closeRequest{closeShared: &closeShared{}, closeAnswers: f.CloseAnswers}
}

func NewCloseRunForTest(f CloseRunFieldsForTest) *closeRun {
	return &closeRun{live: f.Live}
}

func NewCloseStatementForTest(f CloseStatementFieldsForTest) *closeStatement {
	return &closeStatement{snapshot: f.Snapshot}
}

func NewCloseViewForTest(f CloseViewFieldsForTest) *closeView {
	return &closeView{asked: f.Asked, closeStatement: f.CloseStatement}
}

func NewCommitPullsAnswerForTest(f CommitPullsAnswerFieldsForTest) *commitPullsAnswer {
	return &commitPullsAnswer{pulls: f.Pulls}
}

func NewHolderLivenessForTest(f HolderLivenessFieldsForTest) *holderLiveness {
	return &holderLiveness{fetched: f.Fetched, holder: f.Holder}
}

func NewIssueCommentForTest(f IssueCommentFieldsForTest) *IssueComment {
	return &IssueComment{Author: f.Author, Words: f.Words}
}

type NewIssueSettingsForTest = NewIssueSettings

func NewIssueWriteCallForTest(f IssueWriteCallFieldsForTest) *IssueWriteCall {
	return &IssueWriteCall{AdviceRoute: f.AdviceRoute, Comment: f.Comment, Fields: f.Fields, Key: f.Key, Outliving: f.Outliving, Writer: f.Writer}
}

func NewIssueWriterForTest(f IssueWriterFieldsForTest) *IssueWriter {
	return &IssueWriter{Actor: f.Actor}
}

func NewJudgementForTest(f JudgementFieldsForTest) *Judgement {
	return &Judgement{Holder: f.Holder, Live: f.Live}
}

func NewLegionBoardIssueForTest(f LegionBoardIssueFieldsForTest) *legionBoardIssue {
	return &legionBoardIssue{key: f.Key, state: f.State}
}

func NewLiveFactsForTest(f LiveFactsFieldsForTest) *liveFacts {
	return &liveFacts{readOnly: f.ReadOnly, server: f.Server}
}

func NewMergeRefreshForTest(f MergeRefreshFieldsForTest) *mergeRefresh {
	return &mergeRefresh{outcome: f.Outcome}
}

func NewMissedCIForTest(f MissedCIFieldsForTest) *missedCI {
	return &missedCI{attributed: f.Attributed, proved: f.Proved}
}

func NewPersonRuleForTest(f PersonRuleFieldsForTest) *PersonRule {
	return &PersonRule{Forcible: f.Forcible, Override: f.Override}
}

func NewPredicateAnswerForTest(f PredicateAnswerFieldsForTest) *predicateAnswer {
	return &predicateAnswer{failed: f.Failed, learned: f.Learned}
}

func NewProvedCIForTest(f ProvedCIFieldsForTest) *provedCI {
	return &provedCI{check: f.Check, heads: f.Heads, name: f.Name}
}

var NewReaderForTest = newReader

func NewResultsViewForTest(f ResultsViewFieldsForTest) *ResultsView {
	return &ResultsView{closeChecks: f.CloseChecks}
}

func NewRouteRosterForTest(f RouteRosterFieldsForTest) *RouteRoster {
	return &RouteRoster{Reason: f.Reason}
}

func NewServiceSubjectListForTest(f ServiceSubjectListFieldsForTest) *serviceSubjectList {
	return &serviceSubjectList{entries: f.Entries}
}

func NewStoredDecisionForTest(f StoredDecisionFieldsForTest) *storedDecision {
	return &storedDecision{answers: f.Answers}
}

func NewViewCISourceForTest(f ViewCISourceFieldsForTest) *viewCISource {
	return &viewCISource{misses: f.Misses, remote: f.Remote, view: f.View}
}

func NewViewFactsForTest(f ViewFactsFieldsForTest) *viewFacts {
	return &viewFacts{branches: f.Branches, now: f.Now, remote: f.Remote}
}

var NormalizeLabelsForTest = NormalizeLabels

func PageOfForTest[T any](items []T, query PageQuery) Page[T] { return PageOf[T](items, query) }

var ParentDepthCapSQLForTest = ParentDepthCapSQL

type ParentStatusConflictForTest = ParentStatusConflict

var ParkPlansStopForTest = ParkPlansStop

var ParseAdvancesFilterForTest = ParseAdvancesFilter

var ParseIssueDueDateForTest = parseIssueDueDate

var ParsePriorityFilterForTest = ParsePriorityFilter

var ParseStatusFilterForTest = ParseStatusFilter

type PersonRuleFieldsForTest struct {
	Forcible bool
	Override bool
}

type PersonRuleForTest = PersonRule

const PlainReadWorkMemForTest = plainReadWorkMem

func PredicateAnswerFailedForTest(v *predicateAnswer) bool { return v.failed }

type PredicateAnswerFieldsForTest struct {
	Failed  bool
	Learned bool
}

type PredicateAnswerForTest = predicateAnswer

const PrioritiesLiveAtCutTermForTest = PrioritiesLiveAtCutTerm

var PriorityBacklogStatusesForTest = PriorityBacklogStatuses

type ProgressScanForTest = progressScan

var ProgressScanResolveForTest = (*progressScan).resolve

var ProgressScanTargetsForTest = (*progressScan).targets

type ProvedCIFieldsForTest struct {
	Check *displaymodel.CheckBlock
	Heads []delivery.NewestHead
	Name  string
}

type ProvedCIForTest = provedCI

var QueuedRouteRosterFinishForTest = (*queuedRouteRoster).finish

type QueuedRouteRosterForTest = queuedRouteRoster

func QueuedRouteRosterNowForTest(v *queuedRouteRoster) time.Time { return v.now }

func QueuedRouteRosterSentForTest(v *queuedRouteRoster) time.Time { return v.sent }

func QueuedRouteRosterSetNowForTest(v *queuedRouteRoster, now time.Time) { v.now = now }

var ReadOutageItemForTest = ReadOutageItem

func RefreshedMergePullForTest(v *refreshedMerge) delivery.MergedPullRequest { return v.pull }

const RepoLabelPrefixForTest = repoLabelPrefix

type RepoScanForTest = repoScan

var RepoScanResolveForTest = (*repoScan).resolve

var RepoScanTargetsForTest = (*repoScan).targets

var ResolveIssueWaitsForTest = resolveIssueWaits

type ResultsViewFieldsForTest struct {
	CloseChecks bool
}

type RiskTextsForTest = RiskTexts

func RosterCacheBuiltSentForTest(v *RosterCache) *time.Time { return &v.built.sent }

func RosterCacheFetchedForTest(v *RosterCache) *RouteRoster { return &v.fetched }

func RosterCacheFetchForTest(v *RosterCache) *rosterFetch { return v.fetch }

func RosterCacheForgetForTest(v *RosterCache) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fetched, v.built.sent = RouteRoster{}, time.Time{}
}

type RosterCacheForTest = RosterCache

var RosterCacheKeepForTest = (*RosterCache).keep

var RosterCacheRememberForTest = (*RosterCache).remember

func RosterCacheSetTookForTest(v *RosterCache, took time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.took = took
}

func RosterCacheStorageForTest(v *RosterCache) (storing, pending *rosterStorage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.storing, v.pending
}

func RosterCacheWaitingForTest(v *RosterCache) *atomic.Int32 { return &v.waiting }

func RosterFetchAheadForTest(v *rosterFetch) time.Time { return v.ahead }

type RosterFetchForTest = rosterFetch

func RosterFetchRosterForTest(v *rosterFetch) RouteRoster { return v.roster }

func RosterFetchStoredForTest(v *rosterFetch) <-chan struct{} { return v.stored }

func RosterStorageRosterForTest(v *rosterStorage) RouteRoster { return v.roster }

func RosterStorageStoredForTest(v *rosterStorage) <-chan struct{} { return v.stored }

func RouteRosterAnsweredForTest(v *RouteRoster) bool { return v.Answered }

func RouteRosterAnsweredOfForTest(v RouteRoster) bool { return v.Answered }

var RouteRosterBlockingClaimHoldersForTest = RouteRoster.blockingClaimHolders

var RouteRosterClaimLivenessForTest = RouteRoster.ClaimLiveness

func RouteRosterErrForTest(v *RouteRoster) error { return v.Err }

type RouteRosterFieldsForTest struct {
	Reason string
}

type RouteRosterForTest = RouteRoster

var RouteRosterJudgeForTest = RouteRoster.Judge

var RouteRosterReachForTest = RouteRoster.Reach

func RouteRosterReasonForTest(v *RouteRoster) string { return v.Reason }

func RouteRosterSentAtForTest(v RouteRoster, sent time.Time) RouteRoster {
	v.sent = sent
	return v
}

func RouteRosterSentForTest(v RouteRoster) time.Time { return v.sent }

var RouteRosterStateForTest = RouteRoster.state

const RouteRosterStateQueryForTest = routeRosterStateQuery

const RouteRosterStoreTimeoutForTest = routeRosterStoreTimeout

const RouteRosterTimeoutForTest = RouteRosterTimeout

var ScanIssueRowForTest = ScanIssueRow

var ServerCaptureCloseViewForTest = (*Server).captureCloseView

var ServerCloseRunOfForTest = (*Server).closeRunOf

var ServerDecideFromStorageForTest = (*Server).decideFromStorage

var ServerDiscoverIssueChecksForTest = (*Server).discoverIssueChecks

var ServerFillCloseMissesForTest = (*Server).fillCloseMisses

var ServerPrepareCloseRunForTest = (*Server).prepareCloseRun

var ServerRunCloseChecksForTest = (*Server).runCloseChecks

var ServerSendRouteRosterForTest = (*Server).sendRouteRoster

var ServerStoreRouteRosterForTest = (*Server).storeRouteRoster

var ServesServiceTokenForTest = servesServiceToken

const ServiceListAccessAccountsForTest = serviceListAccessAccounts

type ServiceListForTest = ServiceList

const ServiceListNoneForTest = serviceListNone

const ServiceListProjectRepositoryReadersForTest = serviceListProjectRepositoryReaders

type ServiceSubjectListFieldsForTest struct {
	Entries []ServiceSubject
}

type ServiceSubjectListsForTest = serviceSubjectLists

var SettingsScopeForTest = SettingsScope

type StatusChangeMoveForTest = StatusChangeMove

const StatusChangeRuleSentenceForTest = StatusChangeRuleSentence

var StatusGroupForTest = StatusGroup

var StopCauseOfForTest = stopCauseOf

var StoredDecisionAgreesForTest = storedDecision.agrees

func StoredDecisionAnswersForTest(v *storedDecision) map[string]string { return v.answers }

func StoredDecisionAnswersOfForTest(v storedDecision) map[string]string { return v.answers }

var StoredDecisionDecidesAsForTest = storedDecision.decidesAs

type StoredDecisionFieldsForTest struct {
	Answers map[string]string
}

type StoredDecisionForTest = storedDecision

func StoredDecisionMissesForTest(v *storedDecision) *closeMisses { return &v.misses }

var StoredDecisionPassesForTest = storedDecision.passes

func StoredDecisionReasonsForTest(v *storedDecision) map[string]string { return v.reasons }

const StoreRouteRosterQueryForTest = storeRouteRosterQuery

func TitleWordMarkedForTest(v *titleWord) bool { return v.marked }

func TitleWordTextForTest(v *titleWord) string { return v.text }

var TitleWordsForTest = titleWords

type UpdateIssueInputForTest = UpdateIssueInput

var V2CutRootsForTest = v2CutRoots

var V2IssueFilterSetHasFilterForTest = v2IssueFilterSet.hasFilter

var V2IssueListBuiltByKeyForTest = V2IssueListBuiltByKey

var V2IssueListTextForTest = v2IssueListText

func V2IssueListTextKeyCountForTest(v *v2IssueListTextKey) bool { return v.count }

func V2IssueListTextKeyFiltersForTest(v *v2IssueListTextKey) v2IssueFilterSet { return v.filters }

type V2IssueListTextKeyForTest = v2IssueListTextKey

func V2IssueListTextKeyContinuedForTest(v *v2IssueListTextKey) bool { return v.continued }

func V2IssueListTextKeyRoutesForTest(v *v2IssueListTextKey) bool { return v.routes }

type V2OrderForTest = v2Order

var V2OrderNameForTest = v2Order.name

const V2OrderRankForTest = v2OrderRank

var V2OrderRankForTest2 = v2Order.rank

const V2OrderRankReversedForTest = v2OrderRankReversed

const V2OrderStatusForTest = v2OrderStatus

const V2OrderStatusReversedForTest = v2OrderStatusReversed

var NextParametersForTest = NextParameters

var IssueContinuedFilteredForTest = issueContinuedFiltered

var IssueContinuedKeyWriteForTest = issueContinuedKeyWrite

type IssueContinuationRowForTest = issueContinuationRow

func NewIssueContinuationRowForTest(id uuid.UUID, owner, route, path, filters string, projects []string) IssueContinuationRowForTest {
	return issueContinuationRow{id: id, owner: owner, route: route, path: path, filters: filters, projects: projects}
}

var IssueContinuationRowArgumentsForTest = issueContinuationRow.arguments

var ReadKeptKeysForTest = readKeptKeys

const PageTokenExpiredMessageForTest = pageTokenExpiredMessage

const PageTokenLostMessageForTest = pageTokenLostMessage

const IssueContinuationRowArgumentCountForTest = issueContinuationRowArguments

const IssueContinuationTransactionStatementForTest = issueContinuationTransactionStatement

var IssueKeyStatementPinsForTest = issueKeyStatementPins

var IssueKeyStatementPlannerForTest = issueKeyStatementPlanner

func KeyStatementSettingsSetForTest(v *keyStatementSettings) string { return v.set }

func KeyStatementSettingsRestoreForTest(v *keyStatementSettings) string { return v.restore }

const IssueKeyStatementWorkMemForTest = issueKeyStatementWorkMem

const IssueKeyStatementRandomPageCostForTest = issueKeyStatementRandomPageCost

const IssueListFiltersV2WithAccessParametersForTest = issueListFiltersV2WithAccessParameters

var V2OrdersForTest = v2Orders

var ServerPrioritySideDropsForTest = (*Server).prioritySideDrops

var V2PersonScopeForTest = V2PersonScope

type ViewCISourceFieldsForTest struct {
	Misses *closeMisses
	Remote *closeRemote
	View   *closeCI
}

func ViewCISourceMissedForTest(v *viewCISource) bool { return v.missed }

type ViewFactsFieldsForTest struct {
	Branches map[delivery.CloseBranchQuery]delivery.CloseBranchFact
	Now      time.Time
	Remote   *closeRemote
}

type ViewFactsForTest = viewFacts

func ViewFactsMissesForTest(v *viewFacts) *closeMisses { return &v.misses }

func ViewFactsProposedForTest(v *viewFacts) *bool { return &v.proposed }

func ViewFactsUnstoredForTest(v *viewFacts) *closeMisses { return &v.unstored }

var WriteIssueComponentsForTest = writeIssueComponents

func VerifiedCloseDeploysForTest(read *VerifiedCloseCheckRead, repo string) CloseDeploySampleForTest {
	return CloseDeploysForTest(read.Close, repo)
}

func VerifiedCloseReadsExactBranchesForTest(read *VerifiedCloseCheckRead) bool {
	return read.readsExactBranches()
}

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LensKindReadForTest = LensKindRead
