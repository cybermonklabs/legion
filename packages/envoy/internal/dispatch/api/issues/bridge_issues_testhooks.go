//go:build testhooks

package issues

import (
	"net/http"

	apicontext "context"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AppendActorJSONForTest = appendActorJSON

const DefaultIssueStreamBlockCapForTest = defaultIssueStreamBlockCap

const DefaultIssueStreamBlockSizeForTest = defaultIssueStreamBlockSize

const DefaultIssueStreamRunForTest = defaultIssueStreamRun

func EncodeIssuesForTest(ctx apicontext.Context, origins *core.StreamOrigins, issues []displaymodel.IssueSummary) ([]byte, error) {
	stream := &IssueStream{origins: origins}
	err := stream.encode(ctx, nil, issues, true)
	return stream.encoder.out, err
}

type DecisionReadingForTest = decisionReading

func EntryJSONErrForTest(v *entryJSON) error { return v.err }

type EntryJSONFieldsForTest struct {
	Out []byte
}

func EntryJSONOutForTest(v *entryJSON) *[]byte { return &v.out }

type HandoffBodyForTest = handoffBody

type HandoffV2ForTest = handoffV2

func IssueBlockActorsForTest(v *IssueBlock) issuekit.ActorDecodeCache { return v.actors }

var IssueBlocksStatementAtCutForTest = issueBlocksStatementAtCut

var IssueBlocksStatementForTest = issueBlocksSelect(`issue_links where target_key = $1 and kind = 'blocked_by'`)

var IssueChildrenStatementAtCutForTest = issueChildrenStatementAtCut

var IssueChildrenStatementForTest = issueChildrenStatement

var SeenIssueChildrenStatementForTest = seenIssueChildrenStatement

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

const IssueListProjectFilterForTest = issueListProjectFilter

type IssueListQueryForTest = issueListQuery

var IssueListReadBeginForTest = (*issueListRead).begin

var IssueListReadReleaseForTest = (*issueListRead).release

var IssueListReadSendForTest = (*issueListRead).send

const IssueListRowColumnsForTest = issueListRowColumns

type IssueMapArrowForTest = issueMapArrow

type IssueMapCardFieldsForTest struct {
	IssueMapHead issueMapHead
}

type IssueMapCardForTest = issueMapCard

type IssueMapHeadForTest = issueMapHead

type IssueMapLaneForTest = issueMapLane

type IssueMapLinkForTest = issueMapLink

type IssueMapNodeForTest = issueMapNode

type IssueMapOutsideForTest = issueMapOutside

type IssueMapOutsideIssueForTest = issueMapOutsideIssue

var IssueMapPrioritiesStatementForTest = issueMapPrioritiesStatement

type IssueMapResponseForTest = issueMapResponse

type IssueMapTooLargeForTest = issueMapTooLarge

const IssueMapWalkBoundForTest = IssueMapWalkBound

var IssueMapWalkStatementForTest = issueMapWalkStatement

type IssuePageFieldsForTest struct {
	Limit  int
	Offset int
}

type IssuePageForTest = IssuePage

var IssuePageHoldingForTest = IssuePage.holding

func IssuePageLimitForTest(v *IssuePage) int { return v.limit }

func IssuePageOffsetForTest(v *IssuePage) int { return v.offset }

type IssuePullRequestV2ForTest = issuePullRequestV2

var IssueRowsQueryForTest = issueRowsQuery

var IssueRunFillForTest = (*issueRun).fill

func IssueRunPartsForTest(v *issueRun) [][issueFactCount]IssueFactRows { return v.parts }

var IssueRunQueueForTest = (*issueRun).queue

const IssueStreamCursorForTest = issueStreamCursor

func IssueStreamKeyedForTest(v *IssueStream) *issueRun { return &v.keyed }

var IssueStreamNextForTest = (*IssueStream).next

const IssueStreamPlanSettingsForTest = issueStreamPlanSettings

func IssueStreamReadForTest(v *IssueStream) int { return v.read }

func IssueStreamReaderForTest(v *IssueStream) *IssueBlock { return v.Reader }

var IssueSummaryJoinsForTest = issueSummaryJoins

type IssueTreeTextSourceFieldsForTest struct{ Trees bool }

func NewIssueTreeTextSourceForTest(f IssueTreeTextSourceFieldsForTest) *IssueTreeTextSource {
	return &IssueTreeTextSource{Trees: f.Trees}
}

type IssueTreeQueryForTest = IssueTreeQuery

var LayoutIssueMapForTest = layoutIssueMap

const ListingChainAtCutForTest = listingChainAtCut

func ListingReadsAdvancesTermsForTest(v *listingReads) string { return v.advancesTerms }

var ListingReadsAtCutForTest = listingReadsAtCut

func ListingReadsFilterTermsForTest(v *listingReads) string { return v.filterTerms }

func ListingReadsValueTermsForTest(v *listingReads) string { return v.valueTerms }

func ListingReadsValuesForTest(v *listingReads) ListingValues { return v.values }

func ListingTextCountForTest(v *ListingText) string { return v.count }

type ListingTextForTest = ListingText

func ListingTextKeysForTest(v *ListingText) string { return v.keys }

func ListingTextNeedsRosterOfForTest(v ListingText) string { return v.needsRoster }

func ListingTextPageForTest(v *ListingText) string { return v.page }

func ListingTextPairEveryForTest(v *listingTextPair) *ListingText { return &v.every }

type ListingTextPairForTest = listingTextPair

var ListingTextPairPickForTest = listingTextPair.pick

func ListingTextPairPinnedForTest(v *listingTextPair) *ListingText { return &v.pinned }

func ListingTextsAtCutForTest(v *listingTexts) string { return v.atCut }

type ListingTextsForTest = listingTexts

func ListingTextsNowForTest(v *listingTexts) *listingTextPair { return &v.now }

func ListingTextsPagedAtCutForTest(v *listingTexts) string { return v.pagedAtCut }

func ListingTextsRoutedForTest(v *listingTexts) *listingTextPair { return &v.routed }

var ListingTextsV1ForTest = listingTextsV1

const MaxRoleHolderSessionBytesForTest = maxRoleHolderSessionBytes

func NewEntryJSONForTest(f EntryJSONFieldsForTest) *entryJSON {
	return &entryJSON{out: f.Out}
}

var NewIssueBlockForTest = newIssueBlock

func NewIssueMapCardForTest(f IssueMapCardFieldsForTest) *issueMapCard {
	return &issueMapCard{issueMapHead: f.IssueMapHead}
}

func NewIssuePageForTest(f IssuePageFieldsForTest) *IssuePage {
	return &IssuePage{limit: f.Limit, offset: f.Offset}
}

var NewIssueRunForTest = newIssueRun

func NewStatusChangeRunForTest(f StatusChangeRunFieldsForTest) *StatusChangeRun {
	return &StatusChangeRun{CallerName: f.CallerName, Key: f.Key, Moved: f.Moved, Resumed: f.Resumed}
}

var ParseIssuePageForTest = parseIssuePage

var ParseIssueTreeQueryForTest = ParseIssueTreeQuery

var ParseRouteStatusFilterForTest = parseRouteStatusFilter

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

type PutNewIssueSettingsInputForTest = putNewIssueSettingsInput

var QueueIssuesByKeyForTest = queueIssuesByKey

var RankListingsV1ForTest = rankListingsV1

var RankProjectListingsV1ForTest = rankProjectListingsV1

var ReadIssueKeysForTest = readIssueKeys

const RecoveryPointReadForTest = RecoveryPointRead

var ServerConfiguredNewIssueForTest = (*Server).configuredNewIssue

func ServerDeleteNewIssueSettingsFuncForTest(v *Server) func(w http.ResponseWriter, r *http.Request) {
	return v.deleteNewIssueSettings
}

type PendingRankOrderForTest = pendingRankOrder

var ServerReadPendingRankOrderForTest = (*Server).readPendingRankOrder

var ServerPublishRankOrderForTest = (*Server).publishRankOrder

func ServerPublishRankOrdersForTest(s *Server, ctx apicontext.Context) error {
	for {
		waiting, err := s.projectsAwaitingRankOrder(store.WithSystemWork(ctx))
		if err != nil || len(waiting) == 0 {
			return err
		}
		for _, project := range waiting {
			if err := s.computeRankOrder(ctx, project); err != nil {
				return err
			}
		}
	}
}

var ServerTakeIssueListReadForTest = (*Server).takeIssueListRead

type StatusChangeRunFieldsForTest struct {
	CallerName string
	Key        string
	Moved      []core.StatusChangeMove
	Resumed    *core.StatusChangeRecovery
}

func StatusChangeRunMovedForTest(v *StatusChangeRun) []core.StatusChangeMove { return v.Moved }

var StatusChangeRunNamedCommentForTest = (*StatusChangeRun).NamedComment

func StatusChangeRunResumedForTest(v *StatusChangeRun) *core.StatusChangeRecovery { return v.Resumed }

var TreeCursorEncodeForTest = TreeCursor.Encode

type TreeCursorForTest = TreeCursor

var WriteIssueSummaryJSONForTest = writeIssueSummaryJSON

var ZeroPriorityStatusCountsForTest = zeroPriorityStatusCounts

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BacklogMoveLateralForTest = BacklogMoveLateral

var ChangedAfterCursorForTest = changedAfterCursor

const ChangedAfterSinceWaitForTest = changedAfterSinceWait

var DedupeTrimmedKeysForTest = dedupeTrimmedKeys

var IssueCrossParentSQLForTest = issueCrossParentSQL

type IssueDetailForTest = IssueDetail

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

type IssuePullRequestForTest = IssuePullRequest

const IssueRunPartForTest = IssueRunPart

var IssueSummaryColumnsForTest = IssueSummaryColumns

type IssueSummaryDocumentForTest = IssueSummaryDocument

type IssueSummaryForTest = IssueSummary

type IssueSummaryRowForTest = IssueSummaryRow

func IssueSummaryRowIssueForTest(v *IssueSummaryRow) *displaymodel.IssueSummary { return &v.Issue }

var IssueSummaryRowResolveWithForTest = (*IssueSummaryRow).ResolveWith

var IssueSummaryRowTargetsForTest = (*IssueSummaryRow).Targets

var LabelFilterLimitForTest = LabelFilterLimit

var LabelFoldMapForTest = LabelFoldMap

var ParseAdvancesFilterForTest = ParseAdvancesFilter

var ParsePriorityFilterForTest = ParsePriorityFilter

var ParseStatusFilterForTest = ParseStatusFilter

const PlainReadWorkMemForTest = plainReadWorkMem

var PriorityBacklogStatusesForTest = PriorityBacklogStatuses

var V2CutRootsForTest = v2CutRoots

var V2IssueFilterSetHasFilterForTest = v2IssueFilterSet.hasFilter

var V2IssueListBuiltByKeyForTest = V2IssueListBuiltByKey

var V2IssueListTextForTest = v2IssueListText

func V2IssueListTextKeyCountForTest(v *v2IssueListTextKey) bool { return v.count }

func V2IssueListTextKeyFiltersForTest(v *v2IssueListTextKey) v2IssueFilterSet { return v.filters }

type V2IssueListTextKeyForTest = v2IssueListTextKey

func V2IssueListTextKeyRoutesForTest(v *v2IssueListTextKey) bool { return v.routes }

type V2OrderForTest = v2Order

const V2OrderClosedForTest = v2OrderClosed

const V2OrderClosedReversedForTest = v2OrderClosedReversed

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

var ServerPrioritySideDropsForTest = func(s *core.Server, ctx apicontext.Context, levels []int16, none bool) bool {
	return Of(s).prioritySideDrops(ctx, levels, none)
}

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
