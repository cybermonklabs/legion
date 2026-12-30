//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ActorDecodeCacheForTest = actorDecodeCache

var AppendActorJSONForTest = appendActorJSON

type ArtifactReferenceV2ForTest = artifactReferenceV2

var ArtifactVersionsStatementForTest = artifactVersionsStatement

var AttachmentDispositionForTest = attachmentDisposition

var BacklogMoveLateralForTest = backlogMoveLateral

type BroadcastForTest = broadcast

var BuildRouteRosterForTest = buildRouteRoster

var CandidateSnippetForTest = candidateSnippet

var CardWaitingForTest = cardWaiting

var CarriesLegionForTest = carriesLegion

var ChangedAfterCursorForTest = changedAfterCursor

const ChangedAfterSinceWaitForTest = changedAfterSinceWait

var ClaimBlockedByForTest = claimBlockedBy

var CloneActorForTest = cloneActor

const CloseOutcomeAlreadyClosedForTest = closeOutcomeAlreadyClosed

var CollectDeclaredMembersForTest = collectDeclaredMembers

var CompileV2QueryForTest = compileV2Query

type ComponentsScanForTest = componentsScan

var ComponentsScanResolveForTest = componentsScan.resolve

var ComponentsScanTargetsForTest = (*componentsScan).targets

const ControllerRoleNameForTest = controllerRoleName

var ControllerRuleFaultsForTest = controllerRuleFaults

type CreateAgentTokenResponseForTest = createAgentTokenResponse

type CreateIssueInputForTest = createIssueInput

func CreateIssueInputWaitsForTest(v *createIssueInput) issueWaitsInput { return v.waits }

var DecodeIssueWaitsForTest = decodeIssueWaits

var DedupeTrimmedKeysForTest = dedupeTrimmedKeys

const DefaultIssueStreamBlockCapForTest = defaultIssueStreamBlockCap

const DefaultIssueStreamBlockSizeForTest = defaultIssueStreamBlockSize

const DefaultIssueStreamRunForTest = defaultIssueStreamRun

var DeliveryComponentKeyForTest = deliveryComponentKey

func DeliveryIssueComponentsForTest(v *deliveryIssue) []string { return v.components }

type DispatchUserForTest = dispatchUser

type DocumentSummaryForTest = documentSummary

const DuplicateCandidateLimitForTest = duplicateCandidateLimit

const DuplicateGateTimeoutForTest = duplicateGateTimeout

var DuplicateKeyLexemesForTest = duplicateKeyLexemes

const DuplicateMinTermsForTest = duplicateMinTerms

var DuplicateScoreQueryForTest = duplicateScoreQuery

const DuplicateTitleWordsSQLForTest = duplicateTitleWordsSQL

func EntryJSONErrForTest(v *entryJSON) error { return v.err }

type EntryJSONFieldsForTest struct {
	Out []byte
}

func EntryJSONOutForTest(v *entryJSON) *[]byte { return &v.out }

var EventPayloadJSONForTest = eventPayloadJSON

var ExternalURLForTest = externalURL

func GithubExternalLinkLockKeyForTest(v *githubExternalLink) string { return v.lockKey }

var GithubLinkFormsForTest = githubLinkForms

const GroupDoneForTest = groupDone

type GroupForTest = group

const GroupInWorkForTest = groupInWork

const GroupNotStartedForTest = groupNotStarted

type HandoffBodyForTest = handoffBody

type HandoffV2ForTest = handoffV2

var HistoryRootForTest = historyRoot

type HolderLivenessFieldsForTest struct {
	Fetched bool
	Holder  *envoy.Session
}

const IssueAdvancesColumnsForTest = issueAdvancesColumns

var IssueAdvancesTermsAtCutForTest = issueAdvancesTermsAtCut

var IssueAdvancesTermsForTest = issueAdvancesTerms

const IssueArtifactsStatementForTest = issueArtifactsStatement

const IssueAskRepairTimeoutForTest = issueAskRepairTimeout

func IssueBlockActorsForTest(v *issueBlock) actorDecodeCache { return v.actors }

type IssueBlockerEvidenceForTest = issueBlockerEvidence

var IssueBlocksStatementAtCutForTest = issueBlocksStatementAtCut

var IssueBlocksStatementForTest = issueBlocksStatement

var IssueChildrenStatementAtCutForTest = issueChildrenStatementAtCut

var IssueChildrenStatementForTest = issueChildrenStatement

type IssueCloseActorForTest = issueCloseActor

const IssueCommentCountStatementForTest = issueCommentCountStatement

type IssueCommentFieldsForTest struct {
	Author model.Actor
	Words  func(before model.Issue) string
}

var IssueComponentsTermsAtCutForTest = issueComponentsTermsAtCut

var IssueContinuationRowArgumentsForTest = issueContinuationRow.arguments

const IssueContinuationRowArgumentsForTest2 = issueContinuationRowArguments

type IssueContinuationRowFieldsForTest struct {
	Filters  string
	Id       uuid.UUID
	Owner    string
	Path     string
	Projects []string
	Route    string
}

func IssueContinuationRowIdForTest(v *issueContinuationRow) uuid.UUID { return v.id }

const IssueContinuationTransactionStatementForTest = issueContinuationTransactionStatement

var IssueContinuedFilteredForTest = issueContinuedFiltered

var IssueContinuedKeyWriteForTest = issueContinuedKeyWrite

var IssueCrossParentSQLForTest = issueCrossParentSQL

type IssueDependencyMembersFieldsForTest struct {
	BlockedBy json.RawMessage
	Owner     string
}

type IssueDetailForTest = issueDetail

const IssueExternalLinksStatementForTest = issueExternalLinksStatement

const IssueFactAdvanceForTest = issueFactAdvance

const IssueFactAdvanceRevisionForTest = issueFactAdvanceRevision

const IssueFactCountForTest = issueFactCount

const IssueFactResolvedForTest = issueFactResolved

func IssueFactRowsRowsForTest(v *issueFactRows) []int32 { return v.rows }

var IssueFactsQueryForTest = issueFactsQuery

const IssueGatedStepsStatementForTest = issueGatedStepsStatement

type IssueKeySightForTest = issueKeySight

var IssueKeySightHideForTest = issueKeySight.hide

var IssueKeyStatementPinsForTest = &issueKeyStatementPins

var IssueKeyStatementPlannerForTest = &issueKeyStatementPlanner

const IssueKeyStatementRandomPageCostForTest = issueKeyStatementRandomPageCost

const IssueKeyStatementWorkMemForTest = issueKeyStatementWorkMem

const IssueKeysSeenQueryForTest = issueKeysSeenQuery

const IssueListFiltersForTest = issueListFilters

const IssueListFiltersParametersForTest = issueListFiltersParameters

const IssueListFiltersV2WithAccessParametersForTest = issueListFiltersV2WithAccessParameters

type IssueListItemV2ForTest = issueListItemV2

const IssueListOpenFilterForTest = issueListOpenFilter

var IssueListOrderForTest = issueListOrder

const IssueListProjectFilterForTest = issueListProjectFilter

type IssueListQueryForTest = issueListQuery

const IssueListRowColumnsForTest = issueListRowColumns

type IssueListRowV2ForTest = issueListRowV2

func IssueListRowV2IssueSummaryRowForTest(v *issueListRowV2) *issueSummaryRow {
	return &v.issueSummaryRow
}

func IssueListRowV2LastEventIDForTest(v *issueListRowV2) **int64 { return &v.lastEventID }

var IssueListRowV2ResolveForTest = (*issueListRowV2).resolve

type IssueMapArrowForTest = issueMapArrow

type IssueMapCardFieldsForTest struct {
	IssueMapHead issueMapHead
}

type IssueMapCardForTest = issueMapCard

type IssueMapLaneForTest = issueMapLane

type IssueMapLinkForTest = issueMapLink

type IssueMapNodeForTest = issueMapNode

type IssueMapOutsideForTest = issueMapOutside

type IssueMapOutsideIssueForTest = issueMapOutsideIssue

var IssueMapPrioritiesStatementForTest = issueMapPrioritiesStatement

type IssueMapResponseForTest = issueMapResponse

type IssueMapTooLargeForTest = issueMapTooLarge

const IssueMapWalkBoundForTest = issueMapWalkBound

var IssueMapWalkStatementForTest = issueMapWalkStatement

var IssueMovedJoinForTest = issueMovedJoin

type IssuePageFieldsForTest struct {
	Limit  int
	Offset int
}

type IssuePageForTest = issuePage

var IssuePageHoldingForTest = issuePage.holding

func IssuePageLimitForTest(v *issuePage) int { return v.limit }

func IssuePageOffsetForTest(v *issuePage) int { return v.offset }

type IssuePatchAnswerForTest = issuePatchAnswer

var IssuePriorityFilterTermsOverForTest = issuePriorityFilterTermsOver

var IssueProgressLateralAtCutForTest = issueProgressLateralAtCut

type IssuePullRequestForTest = issuePullRequest

type IssuePullRequestV2ForTest = issuePullRequestV2

const IssueRefKeysQueryForTest = issueRefKeysQuery

const IssueRowCTEsStartForTest = issueRowCTEsStart

type IssueRowFormFieldsForTest struct {
	AtCut       bool
	Eligibility bool
	Progress    bool
}

var IssueRowSelectForTest = issueRowSelect

var IssueRowStatementsForTest = issueRowStatements

var IssueRowsQueryForTest = issueRowsQuery

const IssueRunPartForTest = issueRunPart

func IssueRunPartsForTest(v *issueRun) [][12]issueFactRows { return v.parts }

var IssueRunQueueForTest = (*issueRun).queue

var IssueStatusCaseForTest = issueStatusCase

const IssueStreamCursorForTest = issueStreamCursor

type IssueStreamFieldsForTest struct {
	Reader *issueBlock
	S      *server
}

func IssueStreamKeyedForTest(v *issueStream) *issueRun { return &v.keyed }

var IssueStreamNextForTest = (*issueStream).next

const IssueStreamPlanSettingsForTest = issueStreamPlanSettings

func IssueStreamReadForTest(v *issueStream) int { return v.read }

func IssueStreamReaderForTest(v *issueStream) *issueBlock { return v.reader }

var IssueSummaryColumnsForTest = issueSummaryColumns

type IssueSummaryDocumentForTest = issueSummaryDocument

type IssueSummaryForTest = issueSummary

var IssueSummaryJoinsForTest = issueSummaryJoins

var IssueSummaryReadForTest = issueSummaryRead

type IssueSummaryRowForTest = issueSummaryRow

func IssueSummaryRowIssueForTest(v *issueSummaryRow) *displaymodel.IssueSummary { return &v.issue }

var IssueSummaryRowResolveWithForTest = (*issueSummaryRow).resolveWith

var IssueSummaryRowTargetsForTest = (*issueSummaryRow).targets

type IssueTreeQueryForTest = issueTreeQuery

func IssueWaitsInputTargetsForTest(v *issueWaitsInput) []string { return v.targets }

type IssueWriteCallFieldsForTest struct {
	AdviceRoute string
	Comment     *issueComment
	Fields      updateIssueInput
	Key         string
	Outliving   context.Context
	Writer      issueWriter
}

func IssueWriteResultAppendedForTest(v *issueWriteResult) []*model.Event { return v.appended }

func IssueWriteResultIssueForTest(v *issueWriteResult) model.Issue { return v.issue }

func IssueWriteResultPreviousLastSeqForTest(v *issueWriteResult) int { return v.previousLastSeq }

func IssueWriteResultWroteForTest(v *issueWriteResult) bool { return v.wrote }

type IssueWriterFieldsForTest struct {
	Actor model.Actor
}

type JudgementFieldsForTest struct {
	Holder *model.IssueClaim
	Live   holderLiveness
}

type JudgementForTest = judgement

func KeyStatementSettingsRestoreForTest(v *keyStatementSettings) string { return v.restore }

func KeyStatementSettingsSetForTest(v *keyStatementSettings) string { return v.set }

var LabelFilterLimitForTest = labelFilterLimit

var LabelFoldMapForTest = labelFoldMap

var LabelKeyForTest = labelKey

var LatestArtifactVersionsStatementForTest = latestArtifactVersionsStatement

var LayoutIssueMapForTest = layoutIssueMap

type LegionBoardIssueFieldsForTest struct {
	Key   string
	State legion.IssueState
}

var LegionBoardPopulationCardForTest = (*legionBoardPopulation).card

type LegionBoardPopulationForTest = legionBoardPopulation

var LegionIssueStateOfForTest = legionIssueStateOf

type LensKindReadForTest = lensKindRead

type LensReadKindForTest = lensReadKind

type ListUsersResponseForTest = listUsersResponse

var ListingReadsAtCutForTest = listingReadsAtCut

func ListingReadsFilterTermsForTest(v *listingReads) string { return v.filterTerms }

func ListingReadsValuesForTest(v *listingReads) listingValues { return v.values }

func ListingReadsWalkForTest(v *listingReads) *string { return &v.walk }

func ListingTextCountForTest(v *listingText) string { return v.count }

type ListingTextForTest = listingText

func ListingTextKeysForTest(v *listingText) string { return v.keys }

func ListingTextNeedsRosterOfForTest(v listingText) string { return v.needsRoster }

func ListingTextPageForTest(v *listingText) string { return v.page }

func ListingTextPairEveryForTest(v *listingTextPair) *listingText { return &v.every }

type ListingTextPairForTest = listingTextPair

var ListingTextPairPickForTest = listingTextPair.pick

func ListingTextPairPinnedForTest(v *listingTextPair) *listingText { return &v.pinned }

func ListingTextsAtCutForTest(v *listingTexts) string { return v.atCut }

type ListingTextsForTest = listingTexts

func ListingTextsNowForTest(v *listingTexts) *listingTextPair { return &v.now }

func ListingTextsPagedAtCutForTest(v *listingTexts) string { return v.pagedAtCut }

func ListingTextsRoutedForTest(v *listingTexts) *listingTextPair { return &v.routed }

var ListingTextsV1ForTest = listingTextsV1

var ListingTextsV1LimitedForTest = listingTextsV1Limited

var LoadIssueFormForTest = loadIssueForm

var LoadProjectDeliveryRankForTest = loadProjectDeliveryRank

var LoadTreeIssuesForTest = loadTreeIssues

type LogPageForTest[T any] = logPage[T]

const MaxRoleHolderSessionBytesForTest = maxRoleHolderSessionBytes

var MovedLoginsForTest = movedLogins

const MyReplyKindAgentForTest = myReplyKindAgent

var NameTreeKindsForTest = nameTreeKinds

var NearCopyCheckNotMadeForTest = nearCopyCheckNotMade

var NearCopyDecimalForTest = nearCopyDecimal

func NewEntryJSONForTest(f EntryJSONFieldsForTest) *entryJSON {
	return &entryJSON{out: f.Out}
}

func NewHolderLivenessForTest(f HolderLivenessFieldsForTest) *holderLiveness {
	return &holderLiveness{fetched: f.Fetched, holder: f.Holder}
}

var NewIssueBlockForTest = newIssueBlock

func NewIssueCommentForTest(f IssueCommentFieldsForTest) *issueComment {
	return &issueComment{author: f.Author, words: f.Words}
}

func NewIssueContinuationRowForTest(f IssueContinuationRowFieldsForTest) *issueContinuationRow {
	return &issueContinuationRow{filters: f.Filters, id: f.Id, owner: f.Owner, path: f.Path, projects: f.Projects, route: f.Route}
}

func NewIssueDependencyMembersForTest(f IssueDependencyMembersFieldsForTest) *issueDependencyMembers {
	return &issueDependencyMembers{blockedBy: f.BlockedBy, owner: f.Owner}
}

func NewIssueMapCardForTest(f IssueMapCardFieldsForTest) *issueMapCard {
	return &issueMapCard{issueMapHead: f.IssueMapHead}
}

func NewIssuePageForTest(f IssuePageFieldsForTest) *issuePage {
	return &issuePage{limit: f.Limit, offset: f.Offset}
}

func NewIssueRowFormForTest(f IssueRowFormFieldsForTest) *issueRowForm {
	return &issueRowForm{atCut: f.AtCut, eligibility: f.Eligibility, progress: f.Progress}
}

var NewIssueRunForTest = newIssueRun

type NewIssueSettingsForTest = newIssueSettings

func NewIssueStreamForTest(f IssueStreamFieldsForTest) *issueStream {
	return &issueStream{reader: f.Reader, s: f.S}
}

func NewIssueWriteCallForTest(f IssueWriteCallFieldsForTest) *issueWriteCall {
	return &issueWriteCall{adviceRoute: f.AdviceRoute, comment: f.Comment, fields: f.Fields, key: f.Key, outliving: f.Outliving, writer: f.Writer}
}

func NewIssueWriterForTest(f IssueWriterFieldsForTest) *issueWriter {
	return &issueWriter{actor: f.Actor}
}

func NewJudgementForTest(f JudgementFieldsForTest) *judgement {
	return &judgement{holder: f.Holder, live: f.Live}
}

func NewLegionBoardIssueForTest(f LegionBoardIssueFieldsForTest) *legionBoardIssue {
	return &legionBoardIssue{key: f.Key, state: f.State}
}

func NewPersonRuleForTest(f PersonRuleFieldsForTest) *personRule {
	return &personRule{forcible: f.Forcible, override: f.Override}
}

func NewRelatedMatchesForTest(f RelatedMatchesFieldsForTest) *relatedMatches {
	return &relatedMatches{ids: f.Ids, kinds: f.Kinds, ranks: f.Ranks, writtenAt: f.WrittenAt}
}

func NewRouteRosterForTest(f RouteRosterFieldsForTest) *routeRoster {
	return &routeRoster{reason: f.Reason}
}

func NewServiceSubjectListForTest(f ServiceSubjectListFieldsForTest) *serviceSubjectList {
	return &serviceSubjectList{entries: f.Entries}
}

func NewStatusChangeRunForTest(f StatusChangeRunFieldsForTest) *statusChangeRun {
	return &statusChangeRun{callerName: f.CallerName, key: f.Key, moved: f.Moved, resumed: f.Resumed}
}

var NextParametersForTest = nextParameters

var NormalizeLabelsForTest = normalizeLabels

var P0ClearRefusalForTest = p0ClearRefusal

func PageOfForTest[T any](items []T, query pageQuery) page[T] { return pageOf[T](items, query) }

const PageTokenExpiredMessageForTest = pageTokenExpiredMessage

const PageTokenLostMessageForTest = pageTokenLostMessage

var ParentDepthCapSQLForTest = parentDepthCapSQL

type ParentStatusConflictForTest = parentStatusConflict

var ParentStatusRepairCallForTest = parentStatusRepair.call

type ParentStatusRepairForTest = parentStatusRepair

func ParentStatusRepairKeyForTest(v *parentStatusRepair) string { return v.key }

var ParkPlansStopForTest = parkPlansStop

var ParseAdvancesFilterForTest = parseAdvancesFilter

var ParseIssueDueDateForTest = parseIssueDueDate

var ParseIssuePageForTest = parseIssuePage

var ParseIssueTreeQueryForTest = parseIssueTreeQuery

var ParsePriorityFilterForTest = parsePriorityFilter

var ParseRouteStatusFilterForTest = parseRouteStatusFilter

var ParseStatusFilterForTest = parseStatusFilter

type PersonRuleFieldsForTest struct {
	Forcible bool
	Override bool
}

type PersonRuleForTest = personRule

const PlainReadWorkMemForTest = plainReadWorkMem

type PostHistoryEntryForTest = postHistoryEntry

const PrioritiesLiveAtCutTermForTest = prioritiesLiveAtCutTerm

const PriorityBacklogListTermForTest = priorityBacklogListTerm

var PriorityBacklogStatusesForTest = priorityBacklogStatuses

const PriorityChangedQuoteMaxForTest = priorityChangedQuoteMax

const PriorityClosedWindowForTest = priorityClosedWindow

var PriorityFaultResolveForTest = priorityFault.resolve

const PriorityFaultRowsForTest = priorityFaultRows

var PriorityFromForTest = priorityFrom

var PriorityIDFromTitleForTest = priorityIDFromTitle

const PriorityIDMaxForTest = priorityIDMax

var PriorityIDRefusalForTest = priorityIDRefusal

var PriorityInFlightStatusesForTest = priorityInFlightStatuses

func PriorityListingTextsAfterForTest(v *priorityListingTexts) string { return v.after }

func PriorityListingTextsAtOffsetForTest(v *priorityListingTexts) string { return v.atOffset }

func PriorityListingTextsCountForTest(v *priorityListingTexts) string { return v.count }

func PriorityListingTextsKeysForTest(v *priorityListingTexts) string { return v.keys }

var PriorityListingsForTest = priorityListings

var PriorityListingsLimitedForTest = priorityListingsLimited

const PriorityMembersLiveForTest = priorityMembersLive

const PriorityNewestEventTermForTest = priorityNewestEventTerm

const PriorityNoneWrittenForTest = priorityNoneWritten

const PriorityPageAfterAtCutForTest = priorityPageAfterAtCut

const PriorityPageAfterRefusedForTest = priorityPageAfterRefused

const PriorityPageAfterUndecodedForTest = priorityPageAfterUndecoded

var PriorityPageCursorOfForTest = priorityPageCursorOf

var PriorityProjectFilterForTest = priorityProjectFilter

var PriorityProjectFilterOnForTest = priorityProjectFilterOn

var PriorityReadAnswerFillForTest = priorityReadAnswer.fill

func PriorityReadAnswerNewestForTest(v *priorityReadAnswer) []priorityNewestEvent { return v.newest }

func PriorityReadAnswerParkedForTest(v *priorityReadAnswer) priorityFault { return v.parked }

var PriorityReadAnswerTargetsForTest = (*priorityReadAnswer).targets

var PriorityReadSelectForTest = priorityReadSelect

var PrioritySummaryQueryForTest = prioritySummaryQuery

type ProgressScanForTest = progressScan

var ProgressScanResolveForTest = (*progressScan).resolve

var ProgressScanTargetsForTest = (*progressScan).targets

const ProjectListQueryForTest = projectListQuery

var ProjectWrittenIssueForTest = projectWrittenIssue

type PutNewIssueSettingsInputForTest = putNewIssueSettingsInput

var QueueIssuesByKeyForTest = queueIssuesByKey

func QueuedRouteRosterNowForTest(v *queuedRouteRoster) time.Time { return v.now }

var RankListingsV1ForTest = rankListingsV1

var RankProjectListingsV1ForTest = rankProjectListingsV1

var ReadIssueKeysForTest = readIssueKeys

var ReadKeptKeysForTest = readKeptKeys

var ReadOutageItemForTest = readOutageItem

var ReadParentStatusRepairsForTest = readParentStatusRepairs

var ReaderIssueAsksQueryOpenForTest = readerIssueAsksQueryOpen

const RecoveryPointReadForTest = recoveryPointRead

type RelatedMatchesFieldsForTest struct {
	Ids       []string
	Kinds     []string
	Ranks     []float64
	WrittenAt []time.Time
}

var RelatedTermCountsSQLForTest = relatedTermCountsSQL

var RelatedTermReadOptionsForTest = relatedTermReadOptions

func ReplayRecoveredForTest[T recoveryPoint](
	s *server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) keyedReplay {
	return replayRecovered[T](s, replay)
}

const RepoLabelPrefixForTest = repoLabelPrefix

type RepoScanForTest = repoScan

var RepoScanResolveForTest = (*repoScan).resolve

var RepoScanTargetsForTest = (*repoScan).targets

var ResolveIssueWaitsForTest = resolveIssueWaits

type RewriteWordingReadForTest = rewriteWordingRead

type RiskTextsForTest = riskTexts

func RosterCacheBuiltSentForTest(v *rosterCache) *time.Time { return &v.builtSent }

func RosterCacheFetchForTest(v *rosterCache) *rosterFetch { return v.fetch }

type RosterCacheForTest = rosterCache

var RosterCacheRememberForTest = (*rosterCache).remember

func RosterCacheWaitingForTest(v *rosterCache) *atomic.Int32 { return &v.waiting }

func RouteRosterAnsweredForTest(v *routeRoster) bool { return v.answered }

func RouteRosterAnsweredOfForTest(v routeRoster) bool { return v.answered }

var RouteRosterBlockingClaimHoldersForTest = routeRoster.blockingClaimHolders

var RouteRosterClaimLivenessForTest = routeRoster.claimLiveness

func RouteRosterErrForTest(v *routeRoster) error { return v.err }

type RouteRosterFieldsForTest struct {
	Reason string
}

type RouteRosterForTest = routeRoster

var RouteRosterJudgeForTest = routeRoster.judge

var RouteRosterReachForTest = routeRoster.reach

func RouteRosterReasonForTest(v *routeRoster) string { return v.reason }

const RouteRosterTimeoutForTest = routeRosterTimeout

var RunParentStatusRepairAtBootForTest = runParentStatusRepairAtBoot

var ScanIssueRowForTest = scanIssueRow

var ServerDeliveryIssueFactsForTest = (*server).deliveryIssueFacts

var ServerFinishIssueListingForTest = (*server).finishIssueListing

func ServerGetNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.getNewIssueSettings
}

var ServerInContinuationSnapshotForTest = (*server).inContinuationSnapshot

var ServerInPlainReadSnapshotForTest = (*server).inPlainReadSnapshot

var ServerInReadSnapshotForTest = (*server).inReadSnapshot

var ServerIssueChildBranchForTest = (*server).issueChildBranch

func ServerIssueStreamBeforeFetchForTest(v *server) *func(ctx context.Context, fetch int, tx pgx.Tx) error {
	return &v.issueStreamBeforeFetch
}

func ServerIssueStreamBlockCapForTest(v *server) *int { return &v.issueStreamBlockCap }

func ServerIssueStreamBlockSizeForTest(v *server) *int { return &v.issueStreamBlockSize }

func ServerIssueStreamRunForTest(v *server) *int { return &v.issueStreamRun }

func ServerIssueStreamStatementTimeoutForTest(v *server) *time.Duration {
	return &v.issueStreamStatementTimeout
}

var ServerListRouteRosterForTest = (*server).listRouteRoster

var ServerLoadIssueWithProgressForTest = (*server).loadIssueWithProgress

var ServerOpenIssueListReadForTest = (*server).openIssueListRead

var ServerOwnerIssueReadForTest = (*server).ownerIssueRead

func ServerPriorityPageOffForTest(v *server) *bool { return &v.priorityPageOff }

var ServerPrioritySideDropsForTest = (*server).prioritySideDrops

func ServerPutNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.putNewIssueSettings
}

var ServerQueryListingAtCutForTest = (*server).queryListingAtCut

var ServerQueueRouteRosterForTest = (*server).queueRouteRoster

var ServerReadDuplicateCandidatesForTest = (*server).readDuplicateCandidates

var ServerReadIssueForTest = (*server).readIssue

var ServerReadIssuePageByKeysForTest = (*server).readIssuePageByKeys

var ServerReadIssuePageForTest = (*server).readIssuePage

var ServerReadRouteRosterForTest = (*server).readRouteRoster

var ServerReadVerifiedCloseChecksForTest = (*server).readVerifiedCloseChecks

var ServerRepairIssueAsksOnTickForTest = (*server).repairIssueAsksOnTick

func ServerReplayStatusChangeFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request, point statusChangeRecovery, _ []byte) {
	return v.replayStatusChange
}

var ServerRouteRosterOrUnknownForTest = (*server).routeRosterOrUnknown

var ServerScanIssuePageForTest = (*server).scanIssuePage

var ServerScanIssueSummariesForTest = (*server).scanIssueSummaries

var ServerShapeComponentsReasonsForTest = (*server).shapeComponentsReasons

var ServerSinceHorizonForTest = (*server).sinceHorizon

func ServerStatusChangeAfterStepForTest(v *server) *func(ctx context.Context, step int) {
	return &v.statusChangeAfterStep
}

var ServerSweepClosedIssueAsksTxForTest = (*server).sweepClosedIssueAsksTx

var ServerWriteIssueForTest = (*server).writeIssue

var ServesServiceTokenForTest = servesServiceToken

const ServiceListAccessAccountsForTest = serviceListAccessAccounts

type ServiceListForTest = serviceList

const ServiceListNoneForTest = serviceListNone

const ServiceListProjectRepositoryReadersForTest = serviceListProjectRepositoryReaders

type ServiceSubjectListFieldsForTest struct {
	Entries []ServiceSubject
}

type ServiceSubjectListsForTest = serviceSubjectLists

var SettingsScopeForTest = settingsScope

type StatusChangeConflictForTest = statusChangeConflict

type StatusChangeEntryForTest = statusChangeEntry

type StatusChangeMoveForTest = statusChangeMove

type StatusChangeRecoveryForTest = statusChangeRecovery

type StatusChangeRefusalForTest = statusChangeRefusal

const StatusChangeRuleSentenceForTest = statusChangeRuleSentence

type StatusChangeRunFieldsForTest struct {
	CallerName string
	Key        string
	Moved      []statusChangeMove
	Resumed    *statusChangeRecovery
}

func StatusChangeRunMovedForTest(v *statusChangeRun) []statusChangeMove { return v.moved }

var StatusChangeRunNamedCommentForTest = (*statusChangeRun).namedComment

func StatusChangeRunResumedForTest(v *statusChangeRun) *statusChangeRecovery { return v.resumed }

var StatusGroupForTest = statusGroup

var StopCauseOfForTest = stopCauseOf

type StopNoticeForTest = stopNotice

type StoredVersionAnswerForTest = storedVersionAnswer

type SupersededApprovalGateForTest = supersededApprovalGate

const TestEventArtifactRemovedForTest = testEventArtifactRemoved

const ThreadActivityTimeForTest = threadActivityTime

func TitleWordMarkedForTest(v *titleWord) bool { return v.marked }

func TitleWordTextForTest(v *titleWord) string { return v.text }

var TitleWordsForTest = titleWords

var TreeCursorEncodeForTest = treeCursor.encode

type TreeCursorForTest = treeCursor

type UpdateIssueInputForTest = updateIssueInput

var V2CutRootsForTest = v2CutRoots

var V2IssueFilterSetHasFilterForTest = v2IssueFilterSet.hasFilter

var V2IssueListTextForTest = v2IssueListText

func V2IssueListTextKeyCountForTest(v *v2IssueListTextKey) bool { return v.count }

func V2IssueListTextKeyFiltersForTest(v *v2IssueListTextKey) *v2IssueFilterSet { return &v.filters }

type V2IssueListTextKeyForTest = v2IssueListTextKey

type V2OrderForTest = v2Order

var V2OrderNameForTest = v2Order.name

const V2OrderRankForTest = v2OrderRank

var V2OrderRankForTest2 = v2Order.rank

const V2OrderRankReversedForTest = v2OrderRankReversed

const V2OrderStatusForTest = v2OrderStatus

const V2OrderStatusReversedForTest = v2OrderStatusReversed

var V2OrdersForTest = v2Orders

var V2PersonScopeForTest = v2PersonScope

var V2QueryValuesForTest = v2QueryValues

var WithAdmittedReadsForTest = withAdmittedReads

var WorkflowChangesStatementForTest = workflowChangesStatement

var WorkflowRecordVisibilitySQLForTest = workflowRecordVisibilitySQL

var WriteIssueClaimForTest = writeIssueClaim

var WriteIssueComponentsForTest = writeIssueComponents

var WriteIssueSummaryJSONForTest = writeIssueSummaryJSON

var ZeroPriorityStatusCountsForTest = zeroPriorityStatusCounts
