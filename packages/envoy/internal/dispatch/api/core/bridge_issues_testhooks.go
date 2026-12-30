//go:build testhooks

package core

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ActorDecodeCacheForTest = ActorDecodeCache

var ArtifactVersionsStatementForTest = artifactVersionsStatement

var AttachmentDispositionForTest = attachmentDisposition

var BacklogMoveLateralForTest = BacklogMoveLateral

var BuildRouteRosterForTest = buildRouteRoster

var CandidateSnippetForTest = candidateSnippet

var CardWaitingForTest = cardWaiting

var CarriesLegionForTest = carriesLegion

var ChangedAfterCursorForTest = changedAfterCursor

const ChangedAfterSinceWaitForTest = changedAfterSinceWait

var ClaimBlockedByForTest = ClaimBlockedBy

var CloneActorForTest = cloneActor

// CloseDeploySampleForTest is what the read of a close holds of one repository's deploys.
type CloseDeploySampleForTest struct {
	Held, Implicit bool
	Deploys        []displaymodel.Deploy
}

func closeDeploySampleForTest(reads closeDeployReads, repo string) CloseDeploySampleForTest {
	read, held := reads[repo]
	return CloseDeploySampleForTest{Held: held, Implicit: read.implicit, Deploys: read.before}
}

func CloseDeploysForTest(read *CloseCheckRead, repo string) CloseDeploySampleForTest {
	return closeDeploySampleForTest(read.comparisons.deploys, repo)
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
	return &CloseCheckRead{comparisons: closeCheckComparisons{deploys: deploys}}
}

const CloseOutcomeAlreadyClosedForTest = closeOutcomeAlreadyClosed

var CollectDeclaredMembersForTest = collectDeclaredMembers

type ComponentsScanForTest = ComponentsScan

var ComponentsScanResolveForTest = ComponentsScan.Resolve

var ComponentsScanTargetsForTest = (*ComponentsScan).Targets

const ControllerRoleNameForTest = ControllerRoleName

type CreateAgentTokenResponseForTest = CreateAgentTokenResponse

type CreateIssueInputForTest = CreateIssueInput

func CreateIssueInputWaitsForTest(v *CreateIssueInput) IssueWaitsInput { return v.waits }

var DecodeIssueWaitsForTest = DecodeIssueWaits

var DedupeTrimmedKeysForTest = dedupeTrimmedKeys

var DeliveryComponentKeyForTest = deliveryComponentKey

func DeliveryIssueComponentsForTest(v *deliveryIssue) []string { return v.components }

type DocumentSummaryForTest = DocumentSummary

const DuplicateCandidateLimitForTest = DuplicateCandidateLimit

const DuplicateGateTimeoutForTest = duplicateGateTimeout

const DuplicateMinTermsForTest = duplicateMinTerms

const DuplicateTitleWordsSQLForTest = duplicateTitleWordsSQL

var ErrListenerSilenceForTest = errListenerSilence

var EventPayloadJSONForTest = eventPayloadJSON

var ExternalURLForTest = externalURL

func GithubExternalLinkLockKeyForTest(v *githubExternalLink) string { return v.lockKey }

var GithubLinkFormsForTest = githubLinkForms

const GroupDoneForTest = GroupDone

type GroupForTest = group

const GroupInWorkForTest = groupInWork

const GroupNotStartedForTest = groupNotStarted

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

const IssueContinuationRowArgumentCountForTest = issueContinuationRowArguments

var IssueContinuationRowArgumentsForTest = issueContinuationRow.arguments

type IssueContinuationRowForTest = issueContinuationRow

const IssueContinuationTransactionStatementForTest = issueContinuationTransactionStatement

var IssueContinuedFilteredForTest = issueContinuedFiltered

var IssueContinuedKeyWriteForTest = issueContinuedKeyWrite

var IssueCrossParentSQLForTest = issueCrossParentSQL

type IssueDependencyMembersFieldsForTest struct {
	BlockedBy json.RawMessage
	Owner     string
}

type IssueDetailForTest = IssueDetail

const IssueExternalLinksStatementForTest = IssueExternalLinksStatement

func IssueFactRowsRowsForTest(v *IssueFactRows) []int32 { return v.rows }

var IssueKeyStatementPinsForTest = issueKeyStatementPins

var IssueKeyStatementPlannerForTest = issueKeyStatementPlanner

const IssueKeyStatementRandomPageCostForTest = issueKeyStatementRandomPageCost

const IssueKeyStatementWorkMemForTest = issueKeyStatementWorkMem

const IssueListFiltersV2WithAccessParametersForTest = issueListFiltersV2WithAccessParameters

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

type IssuePatchAnswerForTest = IssuePatchAnswer

var IssuePriorityFilterTermsOverForTest = IssuePriorityFilterTermsOver

var IssueProgressLateralAtCutForTest = IssueProgressLateralAtCut

type IssuePullRequestForTest = IssuePullRequest

const IssueRefKeysQueryForTest = issueRefKeysQuery

const IssueRowCTEsStartForTest = issueRowCTEsStart

var IssueRowSelectForTest = issueRowSelect

const IssueRunPartForTest = IssueRunPart

var IssueStatusCaseForTest = IssueStatusCase

var IssueSummaryColumnsForTest = IssueSummaryColumns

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

func KeyedRouteReplayForTest(v *KeyedRoute) keyedReplay { return v.Replay }

func KeyStatementSettingsRestoreForTest(v *keyStatementSettings) string { return v.restore }

func KeyStatementSettingsSetForTest(v *keyStatementSettings) string { return v.set }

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

type LogPageForTest[T any] = LogPage[T]

var NameTreeKindsForTest = nameTreeKinds

var NearCopyCheckNotMadeForTest = nearCopyCheckNotMade

func NewHolderLivenessForTest(f HolderLivenessFieldsForTest) *holderLiveness {
	return &holderLiveness{fetched: f.Fetched, holder: f.Holder}
}

func NewIssueCommentForTest(f IssueCommentFieldsForTest) *IssueComment {
	return &IssueComment{Author: f.Author, Words: f.Words}
}

func NewIssueContinuationRowForTest(id uuid.UUID, owner, route, path, filters string, projects []string) IssueContinuationRowForTest {
	return issueContinuationRow{id: id, owner: owner, route: route, path: path, filters: filters, projects: projects}
}

func NewIssueDependencyMembersForTest(f IssueDependencyMembersFieldsForTest) *IssueDependencyMembers {
	return &IssueDependencyMembers{BlockedBy: f.BlockedBy, Owner: f.Owner}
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

func NewPersonRuleForTest(f PersonRuleFieldsForTest) *PersonRule {
	return &PersonRule{Forcible: f.Forcible, Override: f.Override}
}

func NewRecoverableWriteForTest(f RecoverableWriteFieldsForTest) *RecoverableWrite[StatusChangeRecovery] {
	return &RecoverableWrite[StatusChangeRecovery]{Replay: f.Replay}
}

func NewRelatedMatchesForTest(f RelatedMatchesFieldsForTest) *relatedMatches {
	return &relatedMatches{ids: f.Ids, kinds: f.Kinds, ranks: f.Ranks, writtenAt: f.WrittenAt}
}

func NewRouteRosterForTest(f RouteRosterFieldsForTest) *RouteRoster {
	return &RouteRoster{Reason: f.Reason}
}

func NewServiceSubjectListForTest(f ServiceSubjectListFieldsForTest) *serviceSubjectList {
	return &serviceSubjectList{entries: f.Entries}
}

var NextParametersForTest = NextParameters

var NormalizeLabelsForTest = NormalizeLabels

var P0ClearRefusalForTest = p0ClearRefusal

func PageOfForTest[T any](items []T, query PageQuery) Page[T] { return PageOf[T](items, query) }

const PageTokenExpiredMessageForTest = pageTokenExpiredMessage

const PageTokenLostMessageForTest = pageTokenLostMessage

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

const PrioritiesLiveAtCutTermForTest = PrioritiesLiveAtCutTerm

var PriorityBacklogStatusesForTest = PriorityBacklogStatuses

const PriorityMembersLiveForTest = PriorityMembersLive

type ProgressScanForTest = progressScan

var ProgressScanResolveForTest = (*progressScan).resolve

var ProgressScanTargetsForTest = (*progressScan).targets

var ProjectWrittenIssueForTest = ProjectWrittenIssue

var QueuedRouteRosterFinishForTest = (*queuedRouteRoster).finish

type QueuedRouteRosterForTest = queuedRouteRoster

func QueuedRouteRosterNowForTest(v *queuedRouteRoster) time.Time { return v.now }

func QueuedRouteRosterSentForTest(v *queuedRouteRoster) time.Time { return v.sent }

func QueuedRouteRosterSetNowForTest(v *queuedRouteRoster, now time.Time) { v.now = now }

var ReadKeptKeysForTest = readKeptKeys

var ReadOutageItemForTest = ReadOutageItem

type RecoverableWriteFieldsForTest struct {
	Replay func(http.ResponseWriter, *http.Request, StatusChangeRecovery, []byte)
}

var RecoveryHandleDecodeForTest = RecoveryHandle[StatusChangeRecovery].decode

const RecoveryPointReadForTest = RecoveryPointRead

func RecoveryRouteKeyedForTest(v *RecoveryRoute) *KeyedRoute { return &v.Keyed }

type RelatedMatchesFieldsForTest struct {
	Ids       []string
	Kinds     []string
	Ranks     []float64
	WrittenAt []time.Time
}

var RelatedTermCountsSQLForTest = relatedTermCountsSQL

const RepoLabelPrefixForTest = repoLabelPrefix

type RepoScanForTest = repoScan

var RepoScanResolveForTest = (*repoScan).resolve

var RepoScanTargetsForTest = (*repoScan).targets

var ResolveIssueWaitsForTest = resolveIssueWaits

type RiskTextsForTest = RiskTexts

func RosterCacheBuiltSentForTest(v *RosterCache) *time.Time { return &v.built.sent }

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

var ServerSendRouteRosterForTest = (*Server).sendRouteRoster

var ServerStoreRouteRosterForTest = (*Server).storeRouteRoster

var ServerPrioritySideDropsForTest = (*Server).prioritySideDrops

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

type StatusChangeConflictForTest = StatusChangeConflict

type StatusChangeMoveForTest = StatusChangeMove

const StatusChangeRuleSentenceForTest = StatusChangeRuleSentence

var StatusGroupForTest = StatusGroup

var StopCauseOfForTest = stopCauseOf

type StopNoticeForTest = stopNotice

const StoreRouteRosterQueryForTest = storeRouteRosterQuery

func TitleWordMarkedForTest(v *titleWord) bool { return v.marked }

func TitleWordTextForTest(v *titleWord) string { return v.text }

var TitleWordsForTest = titleWords

type UpdateIssueInputForTest = UpdateIssueInput

var V2CutRootsForTest = v2CutRoots

var V2IssueFilterSetHasFilterForTest = v2IssueFilterSet.hasFilter

var V2IssueListBuiltByKeyForTest = V2IssueListBuiltByKey

var V2IssueListTextForTest = v2IssueListText

func V2IssueListTextKeyContinuedForTest(v *v2IssueListTextKey) bool { return v.continued }

func V2IssueListTextKeyCountForTest(v *v2IssueListTextKey) bool { return v.count }

func V2IssueListTextKeyFiltersForTest(v *v2IssueListTextKey) *v2IssueFilterSet { return &v.filters }

type V2IssueListTextKeyForTest = v2IssueListTextKey

func V2IssueListTextKeyRoutesForTest(v *v2IssueListTextKey) bool { return v.routes }

type V2OrderForTest = v2Order

var V2OrderNameForTest = v2Order.name

const V2OrderRankForTest = v2OrderRank

var V2OrderRankForTest2 = v2Order.rank

const V2OrderRankReversedForTest = v2OrderRankReversed

const V2OrderStatusForTest = v2OrderStatus

const V2OrderStatusReversedForTest = v2OrderStatusReversed

var V2OrdersForTest = v2Orders

var V2PersonScopeForTest = V2PersonScope

var WithAdmittedReadsForTest = WithAdmittedReads

var WriteIssueComponentsForTest = writeIssueComponents

func VerifiedCloseDeploysForTest(read *verifiedCloseCheckRead, repo string) CloseDeploySampleForTest {
	return closeDeploySampleForTest(read.comparisons.deploys, repo)
}

func VerifiedCloseReadsExactBranchesForTest(read *verifiedCloseCheckRead) bool {
	return read.readsExactBranches()
}
