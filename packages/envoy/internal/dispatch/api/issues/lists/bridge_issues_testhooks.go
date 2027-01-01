//go:build testhooks

package lists

import (
	apicontext "context"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

func EntryJSONErrForTest(v *entryJSON) error { return v.err }

func EntryJSONOutForTest(v *entryJSON) *[]byte { return &v.out }

func IssueBlockActorsForTest(v *IssueBlock) issuekit.ActorDecodeCache { return v.actors }

const IssueFactAdvanceForTest = issueFactAdvance

const IssueFactAdvanceRevisionForTest = issueFactAdvanceRevision

const IssueFactCountForTest = issueFactCount

const IssueFactResolvedForTest = issueFactResolved

var IssueFactsQueryForTest = issueFactsQuery

const IssueListFiltersForTest = issueListFilters

const IssueListFiltersParametersForTest = issueListFiltersParameters

const IssueListProjectFilterForTest = issueListProjectFilter

type IssueListQueryForTest = issueListQuery

var IssueListReadBeginForTest = (*issueListRead).begin

var IssueListReadReleaseForTest = (*issueListRead).release

var IssueListReadSendForTest = (*issueListRead).send

const IssueListRowColumnsForTest = issueListRowColumns

type IssuePageForTest = IssuePage

var IssuePageHoldingForTest = IssuePage.holding

func IssuePageLimitForTest(v *IssuePage) int { return v.limit }

func IssuePageOffsetForTest(v *IssuePage) int { return v.offset }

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

func NewEntryJSONForTest(f apiissues.EntryJSONFieldsForTest) *entryJSON {
	return &entryJSON{out: f.Out}
}

var NewIssueBlockForTest = newIssueBlock

func NewIssuePageForTest(f apiissues.IssuePageFieldsForTest) *IssuePage {
	return &IssuePage{limit: f.Limit, offset: f.Offset}
}

var NewIssueRunForTest = newIssueRun

var ParseIssuePageForTest = parseIssuePage

var ParseRouteStatusFilterForTest = parseRouteStatusFilter

func PriorityListingTextsAfterForTest(v *priorityListingTexts) string { return v.after }

func PriorityListingTextsAtOffsetForTest(v *priorityListingTexts) string { return v.atOffset }

func PriorityListingTextsCountForTest(v *priorityListingTexts) string { return v.count }

func PriorityListingTextsKeysForTest(v *priorityListingTexts) string { return v.keys }

var PriorityListingsForTest = priorityListings

const PriorityPageAfterAtCutForTest = priorityPageAfterAtCut

const PriorityPageAfterRefusedForTest = priorityPageAfterRefused

const PriorityPageAfterUndecodedForTest = priorityPageAfterUndecoded

var PriorityPageCursorOfForTest = priorityPageCursorOf

var QueueIssuesByKeyForTest = queueIssuesByKey

var RankListingsV1ForTest = rankListingsV1

var RankProjectListingsV1ForTest = rankProjectListingsV1

var ReadIssueKeysForTest = readIssueKeys

var ServerTakeIssueListReadForTest = func(s *apiissues.Server, ctx apicontext.Context) (apicontext.Context, *issueListRead, error) {
	return Of(s.Server).takeIssueListRead(ctx)
}

var WriteIssueSummaryJSONForTest = writeIssueSummaryJSON

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ChangedAfterCursorForTest = changedAfterCursor

const ChangedAfterSinceWaitForTest = changedAfterSinceWait

var DedupeTrimmedKeysForTest = dedupeTrimmedKeys

var IssueCrossParentSQLForTest = issueCrossParentSQL

func IssueFactRowsRowsForTest(v *IssueFactRows) []int32 { return v.rows }

type IssueListItemV2ForTest = issueListItemV2

const IssueListOpenFilterForTest = IssueListOpenFilter

type IssueListRowV2ForTest = issueListRowV2

func IssueListRowV2IssueSummaryRowForTest(v *issueListRowV2) *IssueSummaryRow {
	return &v.IssueSummaryRow
}

func IssueListRowV2LastEventIDForTest(v *issueListRowV2) **int64 { return &v.lastEventID }

var IssueListRowV2ResolveForTest = (*issueListRowV2).resolve

var IssueMovedJoinForTest = IssueMovedJoin

const IssueRunPartForTest = IssueRunPart

var IssueSummaryColumnsForTest = IssueSummaryColumns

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

var V2CutRootsForTest = v2CutRoots

var V2IssueFilterSetHasFilterForTest = v2IssueFilterSet.hasFilter

var V2IssueListBuiltByKeyForTest = V2IssueListBuiltByKey

var V2IssueListTextForTest = v2IssueListText

func V2IssueListTextKeyCountForTest(v *v2IssueListTextKey) bool { return v.count }

func V2IssueListTextKeyFiltersForTest(v *v2IssueListTextKey) v2IssueFilterSet { return v.filters }

type V2IssueListTextKeyForTest = v2IssueListTextKey

func V2IssueListTextKeyRoutesForTest(v *v2IssueListTextKey) bool { return v.routes }

type V2OrderForTest = v2Order

const V2OrderCreatedForTest = v2OrderCreated

const V2OrderCreatedReversedForTest = v2OrderCreatedReversed

const V2OrderClosedForTest = v2OrderClosed

const V2OrderClosedReversedForTest = v2OrderClosedReversed

var V2OrderNameForTest = v2Order.name

var V2OrderOfColumnsForTest = v2Order.ofColumns

const V2OrderRankForTest = v2OrderRank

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

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
