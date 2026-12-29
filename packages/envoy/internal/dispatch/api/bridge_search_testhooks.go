//go:build testhooks

package api

import (
	"context"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AskBlockNodeSQLForTest = askBlockNodeSQL

var AskSearchTextOfForTest = askSearchTextOf

const Bm25CountsFillLeaseForTest = bm25CountsFillLease

const CrossProjectGraceForTest = crossProjectGrace

type DecisionBlockCheckForTest = decisionBlockCheck

var DrainSearchItemsQueueForTest = drainSearchItemsQueue

var DuplicateEqualLexemesQueryForTest = duplicateEqualLexemesQuery

var ErrSearchWithoutOriginForTest = errSearchWithoutOrigin

var ErrSearchWithoutViewerForTest = errSearchWithoutViewer

var JoinMeaningSearchArmsForTest = joinMeaningSearchArms

var MarkSnippetForTest = markSnippet

func MeaningProjectScopeCandidateProjectFuncForTest(v meaningProjectScope) func(column string) string {
	return v.candidateProject
}

const MeaningSearchLimitForTest = meaningSearchLimit

func MeaningSlotsRelatedWorkForTest(v *meaningSlots) *semaphore.Weighted { return v.relatedWork }

func MeaningSlotsRelatedWorkOfForTest(v meaningSlots) *semaphore.Weighted { return v.relatedWork }

func MeaningSlotsSharedForTest(v *meaningSlots) *semaphore.Weighted { return v.shared }

func MeaningSlotsSharedOfForTest(v meaningSlots) *semaphore.Weighted { return v.shared }

var MeaningStatementAtACutForTest = meaningStatementAtACut

var MeaningStatementForForTest = meaningStatementFor

var MeaningStatementForSeveralForTest = meaningStatementForSeveral

var MeaningVectorsPacingPauseForTest = MeaningVectorsPacing.pause

var MisnamedAbsentForTest = misnamedAbsent

type NearCopyCheckFieldsForTest struct {
	Outcome string
}

func NearCopyCheckRowIdForTest(v *nearCopyCheckRow) string { return v.id }

func NearCopyCheckRowIssueForTest(v *nearCopyCheckRow) *string { return &v.issue }

var NearCopyCheckUnrecordedForTest = nearCopyCheckUnrecorded

const NearCopyForcedForTest = nearCopyForced

const NearCopyNotMadeForTest = nearCopyNotMade

const NearCopyNotMadeUnrecordedForTest = nearCopyNotMadeUnrecorded

const NearCopyNudgedForTest = nearCopyNudged

const NearCopyPassedForTest = nearCopyPassed

const NearCopyRecordTimeoutForTest = nearCopyRecordTimeout

const NearCopyRefusedForTest = nearCopyRefused

const NearCopyStageConnectForTest = nearCopyStageConnect

const NearCopyStageScoreForTest = nearCopyStageScore

const NearCopyStageTermsForTest = nearCopyStageTerms

func NewNearCopyCheckForTest(f NearCopyCheckFieldsForTest) *nearCopyCheck {
	return &nearCopyCheck{outcome: f.Outcome}
}

var NewNearCopyCheckRowForTest = newNearCopyCheckRow

func NewRelatedExclusionForTest(f RelatedExclusionFieldsForTest) *relatedExclusion {
	return &relatedExclusion{artifactID: f.ArtifactID, issueKey: f.IssueKey}
}

func NewRelatedPickForTest(f RelatedPickFieldsForTest) *relatedPick {
	return &relatedPick{ready: f.Ready, terms: f.Terms}
}

func NewSearchBM25ReadForTest(f SearchBM25ReadFieldsForTest) *searchBM25Read {
	return &searchBM25Read{matched: f.Matched}
}

func NewSearchEngineForTest(f SearchEngineFieldsForTest) *searchEngine {
	return &searchEngine{ranked: f.Ranked}
}

var NewSearchIndexCompactionForTest = newSearchIndexCompaction

func NewSearchStatementsForTest(f SearchStatementsFieldsForTest) *searchStatements {
	return &searchStatements{keyword: f.Keyword, meaningEvery: f.MeaningEvery, meaningJoined: f.MeaningJoined, meaningScoped: f.MeaningScoped}
}

func NewSearchStepClockForTest(f SearchStepClockFieldsForTest) *searchStepClock {
	return &searchStepClock{name: f.Name, started: f.Started}
}

func NewSearchTraceForTest(f SearchTraceFieldsForTest) *searchTrace {
	return &searchTrace{id: f.Id}
}

var NewSearchTraceForTest2 = newSearchTrace

var ParseSearchKindsForTest = parseSearchKinds

type PastAnswerKeyForTest = pastAnswerKey

var PlanMessageNodeForTest = planMessageNode

const ProbeUnknownTermsForTest = probeUnknownTerms

var ProjectKeyProblemForTest = projectKeyProblem

var ReadSearchQueryForTest = readSearchQuery

var ReadyEmbeddingForTest = readyEmbedding

const RelatedAccessTimedOutForTest = relatedAccessTimedOut

const RelatedCommonFloorForTest = relatedCommonFloor

const RelatedExcludeLimitForTest = relatedExcludeLimit

type RelatedExclusionFieldsForTest struct {
	ArtifactID string
	IssueKey   string
}

type RelatedExclusionForTest = relatedExclusion

var RelatedKeywordStatementForTest = relatedKeywordStatement

const RelatedKeywordsOnlyForTest = relatedKeywordsOnly

const RelatedMatchBudgetForTest = relatedMatchBudget

const RelatedMeaningAndKeywordsForTest = relatedMeaningAndKeywords

var RelatedMeaningExcludingQueryForTest = relatedMeaningExcludingQuery

var RelatedMeaningQueryForTest = relatedMeaningQuery

var RelatedOtherProjectsArgumentsForTest = relatedOtherProjectsArguments

var RelatedOtherProjectsSQLForTest = relatedOtherProjectsSQL

type RelatedPickFieldsForTest struct {
	Ready chan struct{}
	Terms relatedTerms
}

type RelatedPickForTest = relatedPick

func RelatedPickReadyForTest(v *relatedPick) chan struct{} { return v.ready }

func RelatedPickTermsForTest(v *relatedPick) *relatedTerms { return &v.terms }

const RelatedReasonMeaningTimeoutForTest = relatedReasonMeaningTimeout

type RelatedRecordForTest = relatedRecord

const RelatedRecordTimeoutForTest = relatedRecordTimeout

const RelatedSearchFailedMissingForTest = relatedSearchFailedMissing

func RelatedStageCrossForTest(v *relatedStage) <-chan []displaymodel.SearchResult { return v.cross }

type RelatedStageForTest = relatedStage

func RelatedStageReasonForTest(v *relatedStage) string { return v.reason }

var RelatedTermsSQLForTest = relatedTermsSQL

var RunBM25CountsFillOnForTest = runBM25CountsFillOn

var RunMeaningVectorIndexPassForTest = runMeaningVectorIndexPass

var RunMeaningVectorsFillOnForTest = runMeaningVectorsFillOn

var RunSearchIndexBuildOnForTest = runSearchIndexBuildOn

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

var RunSearchWordCountsFillOnForTest = runSearchWordCountsFillOn

var ScanBM25ReadForTest = scanBM25Read

const SearchAccessTestMarkerForTest = searchAccessTestMarker

const SearchAsOfAsksOfProjectForTest = searchAsOfAsksOfProject

var SearchAsOfEditedAtForTest = searchAsOfEditedAt

var SearchAsOfEntryIssueAtCutForTest = searchAsOfEntryIssueAtCut

var SearchAsOfIssueStatusForTest = searchAsOfIssueStatus

var SearchAsOfIssueStatusOfForTest = searchAsOfIssueStatusOf

var SearchAsOfKeywordLegsForTest = searchAsOfKeywordLegs

var SearchAsOfKeywordQueryForTest = searchAsOfKeywordQuery

var SearchAsOfLiteralForTest = searchAsOfLiteral

var SearchAsOfMeaningQueryForTest = searchAsOfMeaningQuery

var SearchAsOfMeaningScopedQueryForTest = searchAsOfMeaningScopedQuery

const SearchAsOfMessagesOfProjectForTest = searchAsOfMessagesOfProject

var SearchAsOfPostFiltersForTest = searchAsOfPostFilters

var SearchAsOfQueryForTest = searchAsOfQuery

const SearchAsOfRankedPageForTest = searchAsOfRankedPage

var SearchAsOfShownForTest = searchAsOfShown

var SearchAsOfTextsForTest = searchAsOfTexts

var SearchAsOfVersionAtForTest = searchAsOfVersionAt

var SearchAsOfVersionThenForTest = searchAsOfVersionThen

var SearchAsOfVersionsForTest = searchAsOfVersions

var SearchAsOfVisibleItemForTest = searchAsOfVisibleItem

const SearchAuthorMaxForTest = searchAuthorMax

var SearchBM25CandidatesOfForTest = searchBM25CandidatesOf

var SearchBM25ConditionBoundedForTest = searchBM25ConditionBounded

var SearchBM25ConditionCandidatesForTest = searchBM25ConditionCandidates

const SearchBM25ConditionCandidatesNameForTest = searchBM25ConditionCandidatesName

var SearchBM25ConditionWordsQueryForTest = searchBM25ConditionWordsQuery

const SearchBM25CountIndexForTest = searchBM25CountIndex

var SearchBM25CountSQLForTest = searchBM25CountSQL

func SearchBM25DepthsCandidatesForTest(v *searchBM25Depths) *int { return &v.candidates }

func SearchBM25DepthsCutoffForTest(v *searchBM25Depths) *int { return &v.cutoff }

type SearchBM25DepthsForTest = searchBM25Depths

func SearchBM25DepthsRescoreForTest(v *searchBM25Depths) *int { return &v.rescore }

var SearchBM25FiltersForTest = searchBM25Filters

var SearchBM25LabelForTest = searchBM25Label

var SearchBM25NameQueryForTest = searchBM25NameQuery

const SearchBM25NewestIndexForTest = searchBM25NewestIndex

var SearchBM25OwnerFilterForTest = searchBM25OwnerFilter

func SearchBM25ParamsCountForTest(v *searchBM25Params) int { return v.count }

var SearchBM25ParamsForForTest = searchBM25ParamsFor

type SearchBM25ParamsForTest = searchBM25Params

func SearchBM25ParamsMustOfForTest(v searchBM25Params) int { return v.must }

func SearchBM25ParamsViewerOfForTest(v searchBM25Params) int { return v.viewer }

const SearchBM25PathsForTest = searchBM25Paths

var SearchBM25PlanSettingsForTest = searchBM25PlanSettings

func SearchBM25PlanSettingsNameForTest(v *struct {
	name  string
	value string
}) string { return v.name }

func SearchBM25PlanSettingsValueForTest(v *struct {
	name  string
	value string
}) string { return v.value }

var SearchBM25ProbeForTest = searchBM25Probe

var SearchBM25ProductionDepthsForTest = searchBM25ProductionDepths

const SearchBM25ProjectSharesForTest = searchBM25ProjectShares

func SearchBM25ReadBroadenedForTest(v *searchBM25Read) bool { return v.broadened }

func SearchBM25ReadDeadlineForTest(v *searchBM25Read) *time.Time { return &v.deadline }

func SearchBM25ReadEngineForTest(v *searchBM25Read) searchEngine { return v.engine }

type SearchBM25ReadFieldsForTest struct {
	Matched *int64
}

func SearchBM25ReadIdsForTest(v *searchBM25Read) []string { return v.ids }

func SearchBM25ReadKindsForTest(v *searchBM25Read) []string { return v.kinds }

func SearchBM25ReadListsForTest(v *searchBM25Read) []string { return v.lists }

func SearchBM25ReadMatchedForTest(v *searchBM25Read) **int64 { return &v.matched }

const SearchBM25ReadOrderForTest = searchBM25ReadOrder

var SearchBM25ReadParamsForTest = searchBM25ReadParams

var SearchBM25ReadSQLForTest = searchBM25ReadSQL

var SearchBM25TermsScoreForTest = searchBM25TermsScore

var SearchBM25TextScoreForTest = searchBM25TextScore

var SearchBM25TitleTestsForTest = searchBM25TitleTests

const SearchBM25WideShareForTest = searchBM25WideShare

const SearchBuiltinPathForTest = searchBuiltinPath

var SearchClientConnectionCheckForTest = searchClientConnectionCheck

const SearchCommentKindForTest = searchCommentKind

var SearchConditionWordsBudgetLiteralForTest = searchConditionWordsBudgetLiteral

const SearchConditionWordsFunctionForTest = searchConditionWordsFunction

const SearchCountWorkMemForTest = searchCountWorkMem

const SearchCountWorkMemSizeForTest = searchCountWorkMemSize

const SearchDocumentKindForTest = searchDocumentKind

const SearchEmbedTimeoutForTest = searchEmbedTimeout

const SearchEmbedWaitReserveForTest = searchEmbedWaitReserve

type SearchEngineFieldsForTest struct {
	Ranked string
}

type SearchEngineForTest = searchEngine

var SearchEngineOperatorsForTest = searchEngine.operators

const SearchFallbackEmbedCancelledForTest = searchFallbackEmbedCancelled

const SearchFallbackEmbedFailedForTest = searchFallbackEmbedFailed

const SearchFallbackEmbedTimeoutForTest = searchFallbackEmbedTimeout

const SearchFallbackMeaningTimeoutForTest = searchFallbackMeaningTimeout

const SearchFallbackNoEmbedderForTest = searchFallbackNoEmbedder

var SearchFallbackReasonForTest = searchFallbackReason

type SearchFiltersV2ForTest = searchFiltersV2

const SearchIndexCompactionIntervalForTest = searchIndexCompactionInterval

const SearchIndexCompactionPauseForTest = searchIndexCompactionPause

const SearchIndexCompactionPausedLineForTest = searchIndexCompactionPausedLine

const SearchIndexCompactionReadLineForTest = searchIndexCompactionReadLine

var SearchIndexCompactionRunForTest = (*searchIndexCompaction).run

const SearchIndexStepBusyLineForTest = searchIndexStepBusyLine

const SearchIndexStepCutLineForTest = searchIndexStepCutLine

const SearchIndexStepFailedLineForTest = searchIndexStepFailedLine

const SearchIndexStepLineForTest = searchIndexStepLine

const SearchIssueAboveItsDocumentForTest = searchIssueAboveItsDocument

const SearchItemsDrainFailedForTest = searchItemsDrainFailed

const SearchItemsDrainedForTest = searchItemsDrained

var SearchItemsWorkerForTest = searchItemsWorker

const SearchItemsWorkerRetryForTest = searchItemsWorkerRetry

var SearchKeyFormsForTest = searchKeyForms

var SearchKeysInForTest = searchKeysIn

const SearchKeywordBudgetAtACutForTest = searchKeywordBudgetAtACut

var SearchKeywordFallbackOutcomeForTest = searchKeywordFallbackOutcome

var SearchKindsRankedForTest = searchKinds.ranked

const SearchListKeywordForTest = searchListKeyword

const SearchListTitleForTest = searchListTitle

const SearchMaxLimitForTest = searchMaxLimit

var SearchMeaningAskProjectionForTest = searchMeaningAskProjection

var SearchMeaningIssueProjectionForTest = searchMeaningIssueProjection

var SearchMeaningMessageProjectionForTest = searchMeaningMessageProjection

const SearchMeaningUnindexedKindsForTest = searchMeaningUnindexedKinds

const SearchMessageKindForTest = searchMessageKind

const SearchNoKindForTest = searchNoKind

const SearchOneProjectForTest = searchOneProject

type SearchOpenedHitForTest = searchOpenedHit

var SearchOriginLateralForTest = searchOriginLateral

const SearchOutcomeCanceledForTest = searchOutcomeCanceled

const SearchOutcomeFailedForTest = searchOutcomeFailed

const SearchOutcomeOKForTest = searchOutcomeOK

const SearchOutcomeTimedOutForTest = searchOutcomeTimedOut

var SearchOwnIssueKeysForTest = searchOwnIssueKeys

const SearchOwnKeyLeadForTest = searchOwnKeyLead

const SearchOwnWindowCommentWindowsForTest = searchOwnWindowCommentWindows

const SearchOwnWindowDocumentWindowsForTest = searchOwnWindowDocumentWindows

var SearchParamForTest = searchParam

func SearchParametersAuthorForTest(v *searchParameters) *string { return &v.author }

var SearchParametersFilteredForTest = searchParameters.filtered

var SearchParametersKeywordStatementForTest = searchParameters.keywordStatement

func SearchParametersKeywordsOnlyForTest(v *searchParameters) *bool { return &v.keywordsOnly }

func SearchParametersMissingIndexesForTest(v *searchParameters) *store.SearchIndexSet {
	return &v.missingIndexes
}

var SearchParametersNumberScopeForTest = searchParameters.numberScope

func SearchParametersOwnKeysForTest(v *searchParameters) *[]string { return &v.ownKeys }

var SearchParametersProjectArgumentForTest = searchParameters.projectArgument

func SearchParametersProjectForTest(v *searchParameters) *string { return &v.project }

var SearchParametersProjectScopeForTest = searchParameters.projectScope

func SearchParametersProjectsForTest(v *searchParameters) *[]string { return &v.projects }

var SearchParametersQueryReadingForTest = searchParameters.queryReading

var SearchParametersRanksFirstAtACutForTest = searchParameters.ranksFirstAtACut

var SearchParametersReadableProjectsForTest = searchParameters.readableProjects

func SearchParametersSinceForTest(v *searchParameters) **time.Time { return &v.since }

var SearchParametersStatementsForTest = searchParameters.statements

func SearchParametersStatusForTest(v *searchParameters) *string { return &v.status }

func SearchParametersStopWordsOnlyForTest(v *searchParameters) *bool { return &v.stopWordsOnly }

func SearchParametersUntilForTest(v *searchParameters) **time.Time { return &v.until }

func SearchParametersVersionsForTest(v *searchParameters) **store.TextVersions { return &v.versions }

func SearchParametersViewerForTest(v *searchParameters) *model.Viewer { return &v.viewer }

const SearchPartsGateSQLForTest = searchPartsGateSQL

type SearchPipelineInputsForTest = searchPipelineInputs

var SearchPipelineVersionForTest = searchPipelineVersion

type SearchProjectScopeForTest = searchProjectScope

var SearchProjectScopeOfReadableForTest = searchProjectScope.ofReadable

type SearchQuerierForTest = searchQuerier

func SearchReadingWordsOfForTest(v searchReading) []string { return v.words }

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

var SearchRowFiltersForTest = searchRowFilters

var SearchRowKindsForTest = searchRowKinds

const SearchSeveralProjectsForTest = searchSeveralProjects

const SearchShapeKeywordBusyForTest = searchShapeKeywordBusy

const SearchShapeKeywordDegradedForTest = searchShapeKeywordDegraded

const SearchShapeKeywordForTest = searchShapeKeyword

const SearchShapeMeaningAsOfForTest = searchShapeMeaningAsOf

const SearchShapeMeaningAsOfScopedForTest = searchShapeMeaningAsOfScoped

const SearchShapeMeaningEveryForTest = searchShapeMeaningEvery

const SearchShapeMeaningJoinedForTest = searchShapeMeaningJoined

const SearchShapeMeaningScopedForTest = searchShapeMeaningScoped

func SearchStatementsBm25CountForTest(v *searchStatements) string { return v.bm25Count }

func SearchStatementsBm25CountSeveralForTest(v *searchStatements) string { return v.bm25CountSeveral }

func SearchStatementsBm25CountSeveralUntilForTest(v *searchStatements) string {
	return v.bm25CountSeveralUntil
}

func SearchStatementsBm25CountUntilForTest(v *searchStatements) string { return v.bm25CountUntil }

func SearchStatementsBm25ReadForTest(v *searchStatements) [2]string { return v.bm25Read }

func SearchStatementsBm25ReadNamesForTest(v *searchStatements) [2]bool { return v.bm25ReadNames }

func SearchStatementsBm25ReadSeveralForTest(v *searchStatements) [2]string { return v.bm25ReadSeveral }

func SearchStatementsBm25ReadSeveralUntilForTest(v *searchStatements) [2]string {
	return v.bm25ReadSeveralUntil
}

func SearchStatementsBm25ReadUntilForTest(v *searchStatements) [2]string { return v.bm25ReadUntil }

var SearchStatementsByKindsForTest = &searchStatementsByKinds

type SearchStatementsFieldsForTest struct {
	Keyword       string
	MeaningEvery  string
	MeaningJoined string
	MeaningScoped string
}

type SearchStatementsForTest = searchStatements

func SearchStatementsKeywordSeveralForTest(v *searchStatements) string { return v.keywordSeveral }

func SearchStatementsKeywordSeveralUntilForTest(v *searchStatements) string {
	return v.keywordSeveralUntil
}

func SearchStatementsKeywordUntilForTest(v *searchStatements) string { return v.keywordUntil }

func SearchStatementsMeaningJoinedForTest(v *searchStatements) string { return v.meaningJoined }

func SearchStatementsMeaningJoinedUntilForTest(v *searchStatements) string {
	return v.meaningJoinedUntil
}

func SearchStatementsMeaningSeveralJoinedUntilForTest(v *searchStatements) string {
	return v.meaningSeveralJoinedUntil
}

var SearchStatusCommentVectorSQLForTest = searchStatusCommentVectorSQL

var SearchStatusFilterForTest = searchStatusFilter

const SearchStepAsksAtCutForTest = searchStepAsksAtCut

const SearchStepBM25ReadForTest = searchStepBM25Read

var SearchStepClockEndEmbeddingForTest = searchStepClock.endEmbedding

var SearchStepClockEndForTest = searchStepClock.end

type SearchStepClockFieldsForTest struct {
	Name    string
	Started time.Time
}

var SearchStepClockFinishBM25ForTest = searchStepClock.finishBM25

func SearchStepClockStartedForTest(v *searchStepClock) *time.Time { return &v.started }

const SearchStepDisplayForTest = searchStepDisplay

const SearchStepEmbedForTest = searchStepEmbed

const SearchStepEmbedWaitForTest = searchStepEmbedWait

const SearchStepIndexesForTest = searchStepIndexes

const SearchStepKeysForTest = searchStepKeys

const SearchStepKeywordFallbackForTest = searchStepKeywordFallback

const SearchStepMeaningSlotForTest = searchStepMeaningSlot

const SearchStepNumnodeForTest = searchStepNumnode

const SearchStepPostMarksForTest = searchStepPostMarks

const SearchStepStatementForTest = searchStepStatement

const SearchTermItemsSQLForTest = searchTermItemsSQL

const SearchTermModeFullForTest = searchTermModeFull

const SearchTermModeStepForTest = searchTermModeStep

const SearchTimeoutFallbackBudgetForTest = searchTimeoutFallbackBudget

var SearchTraceEndStatementForTest = (*searchTrace).endStatement

type SearchTraceFieldsForTest struct {
	Id string
}

func SearchTraceHttpStatusForTest(v *searchTrace) **int { return &v.httpStatus }

var SearchTraceNoteShapeForTest = (*searchTrace).noteShape

var SearchTraceNoteVectorSetForTest = (*searchTrace).noteVectorSet

var SearchTraceRecordIDForTest = (*searchTrace).recordID

var SearchTraceSettleForTest = (*searchTrace).settle

var SearchTraceStartBM25ForTest = (*searchTrace).startBM25

var SearchTraceStartForTest = (*searchTrace).start

var SearchTraceStartStatementForTest = (*searchTrace).startStatement

func SearchTraceStatementForTest(v *searchTrace) *searchStepClock { return &v.statement }

func SearchTraceStepsForTest(v *searchTrace) []searchStep { return v.steps }

var SearchTraceTakeForTest = (*searchTrace).take

func SearchTraceTotalUSForTest(v *searchTrace) *int64 { return &v.totalUS }

const SearchUntilForTest = searchUntil

const SearchViewerForTest = searchViewer

const SearchWindowCandidatesForTest = searchWindowCandidates

var SearchWindowLimitForTest = searchWindowLimit

const SearchWordCountsFillLeaseForTest = searchWordCountsFillLease

var ServerAwaitCrossProjectForTest = (*server).awaitCrossProject

func ServerBeforeCrossProjectReadForTest(v *server) *func(ctx context.Context) error {
	return &v.beforeCrossProjectRead
}

func ServerBeforeSearchAskStatesForTest(v *server) *func(ctx context.Context) error {
	return &v.beforeSearchAskStates
}

var ServerBeginKeywordReadForTest = (*server).beginKeywordRead

func ServerBeginKeywordReadFuncForTest(v *server) func(ctx context.Context, parameters searchParameters, bound time.Duration) (pgx.Tx, error) {
	return v.beginKeywordRead
}

var ServerBeginMeaningReadForTest = (*server).beginMeaningRead

func ServerBeginMeaningReadFuncForTest(v *server) func(ctx context.Context, parameters searchParameters, bound time.Duration) (pgx.Tx, error) {
	return v.beginMeaningRead
}

var ServerBeginMeaningScanForTest = (*server).beginMeaningScan

var ServerBeginSearchScanForTest = (*server).beginSearchScan

var ServerDecisionBlockChecksForTest = (*server).decisionBlockChecks

var ServerDrainSearchItemsBeforeSearchForTest = (*server).drainSearchItemsBeforeSearch

var ServerEnsureSearchTermStatsForTest = (*server).ensureSearchTermStats

var ServerFillRelatedItemsForTest = (*server).fillRelatedItems

func ServerKeepLosingKeywordReadForTest(v *server) *bool { return &v.keepLosingKeywordRead }

var ServerMeaningSearchSlotsForTest = (*server).meaningSearchSlots

var ServerMeaningSlotWaitBoundForTest = (*server).meaningSlotWaitBound

func ServerNearCopyRowIDForTest(v *server) *func() string { return &v.nearCopyRowID }

var ServerPickRelatedTermsForTest = (*server).pickRelatedTerms

var ServerRelatedCheckOfForTest = (*server).relatedCheckOf

var ServerRelatedMeaningStageForTest = (*server).relatedMeaningStage

var ServerRelatedOtherProjectsForTest = (*server).relatedOtherProjects

func ServerRelatedRecordRetryingForTest(v *server) *atomic.Int32 { return &v.relatedRecordRetrying }

var ServerRelatedSearchForTest = (*server).relatedSearch

var ServerRunMeaningSearchForTest = (*server).runMeaningSearch

var ServerRunRelatedCheckForTest = (*server).runRelatedCheck

var ServerRunSearchForTest = (*server).runSearch

var ServerSearchAsksAtTheCutForTest = (*server).searchAsksAtTheCut

var ServerSearchBoundsForTest = (*server).searchBounds

func ServerSearchCutKeywordBudgetForTest(v *server) *time.Duration { return &v.searchCutKeywordBudget }

func ServerSearchScannedForTest(v *server) *func(displaymodel.SearchResponse) {
	return &v.searchScanned
}

type ServerSearchStateFieldsForTest struct {
	CutStatementBound      time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	SearchFallbackBudget   time.Duration
}

var ServerStampSearchPostMarksForTest = (*server).stampSearchPostMarks

var ServerStatementBoundForTest = (*server).statementBound

var ServerStoreSearchRecordForTest = (*server).storeSearchRecord

var ServerWriteNearCopyCheckForTest = (*server).writeNearCopyCheck

const ServiceLoginPrefixForTest = serviceLoginPrefix

const SuggestionOtherProjectCountForTest = suggestionOtherProjectCount

var SweepSearchRecordsForTest = sweepSearchRecords

var WindowItemUUIDForTest = windowItemUUID

var WindowItemUUIDOfForTest = windowItemUUIDOf

var WithSearchTraceForTest = withSearchTrace
