//go:build testhooks

package api

import (
	"context"

	"net/http"

	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AppendActorJSONForTest = appendActorJSON

type ArtifactReferenceV2ForTest = artifactReferenceV2

type BroadcastForTest = broadcast

var ClaimBlockedByForTest = claimBlockedBy

var ControllerRuleFaultsForTest = controllerRuleFaults

const ConversationViewForTest = conversationView

const DefaultIssueStreamBlockCapForTest = defaultIssueStreamBlockCap

const DefaultIssueStreamBlockSizeForTest = defaultIssueStreamBlockSize

const DefaultIssueStreamRunForTest = defaultIssueStreamRun

func EntryJSONErrForTest(v *entryJSON) error { return v.err }

type EntryJSONFieldsForTest struct {
	Out []byte
}

func EntryJSONOutForTest(v *entryJSON) *[]byte { return &v.out }

const GroupDoneForTest = groupDone

type GroupForTest = group

const GroupInWorkForTest = groupInWork

const GroupNotStartedForTest = groupNotStarted

type HandoffBodyForTest = handoffBody

type HandoffV2ForTest = handoffV2

type HolderLivenessFieldsForTest struct {
	Fetched bool
	Holder  *envoy.Session
}

const IssueAskRepairTimeoutForTest = issueAskRepairTimeout

func IssueBlockActorsForTest(v *issueBlock) core.ActorDecodeCache { return v.actors }

var IssueBlocksStatementAtCutForTest = issueBlocksStatementAtCut

var IssueBlocksStatementForTest = issueBlocksStatement

var IssueChildrenStatementAtCutForTest = issueChildrenStatementAtCut

var IssueChildrenStatementForTest = issueChildrenStatement

type IssueCollaboratorsForTest = issueCollaborators

const IssueCommentCountStatementForTest = issueCommentCountStatement

const IssueFactAdvanceForTest = issueFactAdvance

const IssueFactAdvanceRevisionForTest = issueFactAdvanceRevision

const IssueFactCountForTest = issueFactCount

const IssueFactResolvedForTest = issueFactResolved

var IssueFactsQueryForTest = issueFactsQuery

const IssueGatedStepsStatementForTest = issueGatedStepsStatement

const IssueListFiltersForTest = issueListFilters

const IssueListFiltersParametersForTest = issueListFiltersParameters

const IssueListOpenFilterAtCutForTest = issueListOpenFilterAtCut

const IssueListProjectFilterForTest = issueListProjectFilter

type IssueListQueryForTest = issueListQuery

type IssueListReadFieldsForTest struct {
	Tx pgx.Tx
}

const IssueListRowColumnsForTest = issueListRowColumns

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

type IssuePageFieldsForTest struct {
	Limit  int
	Offset int
}

type IssuePageForTest = issuePage

var IssuePageHoldingForTest = issuePage.holding

func IssuePageLimitForTest(v *issuePage) int { return v.limit }

func IssuePageOffsetForTest(v *issuePage) int { return v.offset }

var IssuePriorityFilterTermsAtCutForTest = issuePriorityFilterTermsAtCut

type IssuePullRequestV2ForTest = issuePullRequestV2

var IssueRowsQueryForTest = issueRowsQuery

var IssueRunFillForTest = (*issueRun).fill

func IssueRunPartsForTest(v *issueRun) [][issueFactCount]core.IssueFactRows { return v.parts }

var IssueRunQueueForTest = (*issueRun).queue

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

var IssueSummaryJoinsForTest = issueSummaryJoins

var IssueSummaryReadForTest = issueSummaryRead

type IssueTreeQueryForTest = issueTreeQuery

type JudgementFieldsForTest struct {
	Holder *model.IssueClaim
	Live   holderLiveness
}

type JudgementForTest = judgement

var LayoutIssueMapForTest = layoutIssueMap

type LensKindReadForTest = lensKindRead

type LensReadKindForTest = lensReadKind

type ListUsersResponseForTest = listUsersResponse

var ListingReadsAtCutForTest = listingReadsAtCut

func ListingReadsFilterTermsForTest(v *listingReads) string { return v.filterTerms }

func ListingReadsValuesForTest(v *listingReads) core.ListingValues { return v.values }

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

var LoadTreeIssuesForTest = loadTreeIssues

const MaxRoleHolderSessionBytesForTest = maxRoleHolderSessionBytes

const MyReplyKindAgentForTest = myReplyKindAgent

func NewEntryJSONForTest(f EntryJSONFieldsForTest) *entryJSON {
	return &entryJSON{out: f.Out}
}

func NewHolderLivenessForTest(f HolderLivenessFieldsForTest) *holderLiveness {
	return &holderLiveness{fetched: f.Fetched, holder: f.Holder}
}

var NewIssueBlockForTest = newIssueBlock

func NewIssueListReadForTest(f IssueListReadFieldsForTest) *issueListRead {
	return &issueListRead{tx: f.Tx}
}

func NewIssueMapCardForTest(f IssueMapCardFieldsForTest) *issueMapCard {
	return &issueMapCard{issueMapHead: f.IssueMapHead}
}

func NewIssuePageForTest(f IssuePageFieldsForTest) *issuePage {
	return &issuePage{limit: f.Limit, offset: f.Offset}
}

var NewIssueRunForTest = newIssueRun

func NewIssueStreamForTest(f IssueStreamFieldsForTest) *issueStream {
	return &issueStream{reader: f.Reader, s: f.S}
}

func NewJudgementForTest(f JudgementFieldsForTest) *judgement {
	return &judgement{holder: f.Holder, live: f.Live}
}

func NewPersonRuleForTest(f PersonRuleFieldsForTest) *personRule {
	return &personRule{forcible: f.Forcible, override: f.Override}
}

func NewStatusChangeRunForTest(f StatusChangeRunFieldsForTest) *statusChangeRun {
	return &statusChangeRun{callerName: f.CallerName, key: f.Key, moved: f.Moved, resumed: f.Resumed}
}

const OptionIncludeChildrenForTest = optionIncludeChildren

var ParentStatusRepairCallForTest = parentStatusRepair.call

type ParentStatusRepairForTest = parentStatusRepair

func ParentStatusRepairKeyForTest(v *parentStatusRepair) string { return v.key }

var ParseIssuePageForTest = parseIssuePage

var ParseIssueTreeQueryForTest = parseIssueTreeQuery

var ParseRouteStatusFilterForTest = parseRouteStatusFilter

type PersonRuleFieldsForTest struct {
	Forcible bool
	Override bool
}

type PersonRuleForTest = personRule

type PostHistoryEntryForTest = postHistoryEntry

const PriorityBacklogListTermForTest = priorityBacklogListTerm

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

type ProjectControllerRecordForTest = projectControllerRecord

var ProjectListQueryForTest = projectListQuery

type PutNewIssueSettingsInputForTest = putNewIssueSettingsInput

var QueueIssuesByKeyForTest = queueIssuesByKey

var RankListingsV1ForTest = rankListingsV1

var RankProjectListingsV1ForTest = rankProjectListingsV1

var ReadIssueKeysForTest = readIssueKeys

var ReadParentStatusRepairsForTest = readParentStatusRepairs

const RecoveryPointReadForTest = recoveryPointRead

func ReplayRecoveredForTest[T core.RecoveryPoint](
	s *server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) core.KeyedReplay {
	return core.ReplayRecovered[T](s.Server, replay)
}

var RunParentStatusRepairAtBootForTest = runParentStatusRepairAtBoot

var ServerAskUsesForTest = (*server).AskUses

func ServerConfiguredNewIssueForTest(v *server, r *http.Request) (core.NewIssueSettings, error) {
	return v.ConfiguredNewIssue(r.Context())
}

func ServerDeleteNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.deleteNewIssueSettings
}

var ServerDeliveryIssueFactsForTest = (*server).DeliveryIssueFacts

var ServerFinishIssueListingForTest = (*server).finishIssueListing

func ServerGetNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.getNewIssueSettings
}

var ServerInPlainReadSnapshotForTest = (*server).InPlainReadSnapshot

var ServerInReadSnapshotForTest = (*server).InReadSnapshot

func ServerIssueStreamBeforeFetchForTest(v *server) *func(ctx context.Context, fetch int, tx pgx.Tx) error {
	return &v.IssueStreamBeforeFetch
}

func ServerIssueStreamBlockCapForTest(v *server) *int { return &v.IssueStreamBlockCap }

func ServerIssueStreamBlockSizeForTest(v *server) *int { return &v.IssueStreamBlockSize }

func ServerIssueStreamRunForTest(v *server) *int { return &v.IssueStreamRun }

func ServerIssueStreamStatementTimeoutForTest(v *server) *time.Duration {
	return &v.IssueStreamStatementTimeout
}

var ServerListRouteRosterForTest = (*server).ListRouteRoster

var ServerLoadIssueForTest = (*server).LoadIssue

var ServerLoadIssueWithProgressForTest = (*server).LoadIssueWithProgress

func ServerPriorityPageOffForTest(v *server) *bool { return &v.PriorityPageOff }

var ServerPublishPendingRankOrderForTest = (*server).publishPendingRankOrder

func ServerPutNewIssueSettingsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return v.putNewIssueSettings
}

var ServerQueryListingAtCutForTest = (*server).queryListingAtCut

var ServerReadIssueForTest = (*server).readIssue

var ServerReadIssuePageByKeysForTest = (*server).readIssuePageByKeys

var ServerReadIssuePageForTest = (*server).readIssuePage

var ServerReadRouteRosterForTest = (*server).ReadRouteRoster

var ServerRepairIssueAsksOnTickForTest = (*server).repairIssueAsksOnTick

func ServerReplayStatusChangeFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	return v.replayStatusChange
}

var ServerRouteRosterOrUnknownForTest = (*server).RouteRosterOrUnknown

var ServerScanIssuePageForTest = (*server).scanIssuePage

var ServerScanIssueSummariesForTest = (*server).scanIssueSummaries

var ServerShapeComponentsReasonsForTest = (*server).shapeComponentsReasons

var ServerSinceHorizonForTest = (*server).SinceHorizon

var ServerWriteIssueForTest = (*server).WriteIssue

type StatusChangeRunFieldsForTest struct {
	CallerName string
	Key        string
	Moved      []core.StatusChangeMove
	Resumed    *core.StatusChangeRecovery
}

func StatusChangeRunMovedForTest(v *statusChangeRun) []core.StatusChangeMove { return v.moved }

var StatusChangeRunNamedCommentForTest = (*statusChangeRun).namedComment

func StatusChangeRunResumedForTest(v *statusChangeRun) *core.StatusChangeRecovery { return v.resumed }

var StatusGroupForTest = statusGroup

type StoredVersionAnswerForTest = storedVersionAnswer

var TreeCursorEncodeForTest = treeCursor.encode

type TreeCursorForTest = treeCursor

var WriteIssueSummaryJSONForTest = writeIssueSummaryJSON

var ZeroPriorityStatusCountsForTest = zeroPriorityStatusCounts
