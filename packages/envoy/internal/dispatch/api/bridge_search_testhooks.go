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
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskSearchTextOfForTest = askSearchTextOf

const Bm25CountsFillLeaseForTest = bm25CountsFillLease

var ChooseRelatedTermsForTest = chooseRelatedTerms

const CrossProjectGraceForTest = crossProjectGrace

type CrossProjectOutcomeForTest = crossProjectOutcome

type DecisionBlockCheckForTest = decisionBlockCheck

var DrainSearchItemsQueueForTest = drainSearchItemsQueue

const DropUnheldTermsForTest = dropUnheldTerms

var DuplicateEqualLexemesQueryForTest = duplicateEqualLexemesQuery

var DuplicateGateResultNudgeForTest = duplicateGateResult.nudge

var DuplicateGateResultRefusalsForTest = duplicateGateResult.refusals

var ErrSearchWithoutOriginForTest = errSearchWithoutOrigin

var ErrSearchWithoutViewerForTest = errSearchWithoutViewer

var FillRelatedItemsForTest = fillRelatedItems

const HedgeCallFailedLineForTest = hedgeCallFailedLine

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

func NewRelatedCandidateForTest(f RelatedCandidateFieldsForTest) *relatedCandidate {
	return &relatedCandidate{quoted: f.Quoted, relatedTerm: f.RelatedTerm, tf: f.Tf}
}

func NewRelatedCheckRecordForTest(f RelatedCheckRecordFieldsForTest) *relatedCheckRecord {
	return &relatedCheckRecord{record: f.Record, source: f.Source, suggestions: f.Suggestions}
}

func NewRelatedExclusionForTest(f RelatedExclusionFieldsForTest) *relatedExclusion {
	return &relatedExclusion{artifactID: f.ArtifactID, issueKey: f.IssueKey}
}

func NewRelatedPickForTest(f RelatedPickFieldsForTest) *relatedPick {
	return &relatedPick{matched: f.Matched, ready: f.Ready, terms: f.Terms}
}

func NewRelatedRecordForTest(f RelatedRecordFieldsForTest) *relatedRecord {
	return &relatedRecord{crossProject: f.CrossProject, project: f.Project, terms: f.Terms}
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

func PageItemsAsksForTest(v *pageItems) []string { return v.asks }

var PageItemsOfForTest = pageItemsOf

var ParseSearchKindsForTest = parseSearchKinds

type PastAnswerKeyForTest = pastAnswerKey

var PlanMessageNodeForTest = planMessageNode

var PresentSearchTxForTest = presentSearchTx

var ProjectKeyProblemForTest = projectKeyProblem

var ProjectedSearchSnippetSQLForTest = projectedSearchSnippetSQL

var ReadRelatedTermCountsForTest = readRelatedTermCounts

var ReadSearchQueryForTest = readSearchQuery

var ReadyEmbeddingForTest = readyEmbedding

var RefreshEverySearchTermStatsForTest = refreshEverySearchTermStats

var RegisterSearchDegradedForTest = registerSearchDegraded

const RelatedAccessTimedOutForTest = relatedAccessTimedOut

var RelatedAskStatesForTest = relatedAskStates

type RelatedCandidateFieldsForTest struct {
	Quoted      string
	RelatedTerm relatedTerm
	Tf          int
}

type RelatedCandidateForTest = relatedCandidate

type RelatedCheckRecordFieldsForTest struct {
	Record      relatedRecord
	Source      suggestionSource
	Suggestions *displaymodel.Suggestions
}

const RelatedCommonFloorForTest = relatedCommonFloor

const RelatedExcludeLimitForTest = relatedExcludeLimit

type RelatedExclusionFieldsForTest struct {
	ArtifactID string
	IssueKey   string
}

func RelatedInputQuestionForTest(v *relatedInput) *bool { return &v.question }

func RelatedInputRecordForTest(v *relatedInput) *bool { return &v.record }

func RelatedInputSourceForTest(v *relatedInput) *suggestionSource { return &v.source }

func RelatedInputViewerForTest(v *relatedInput) func(context.Context) (model.Viewer, error) {
	return v.viewer
}

var RelatedKeywordStatementForTest = relatedKeywordStatement

const RelatedKeywordsOnlyForTest = relatedKeywordsOnly

var RelatedMatchArgumentsForTest = relatedMatchArguments

const RelatedMatchBudgetForTest = relatedMatchBudget

func RelatedMatchesIdsForTest(v *relatedMatches) *[]string { return &v.ids }

func RelatedMatchesKindsForTest(v *relatedMatches) *[]string { return &v.kinds }

func RelatedMatchesRanksForTest(v *relatedMatches) []float64 { return v.ranks }

type RelatedPickFieldsForTest struct {
	Matched chan struct{}
	Ready   chan struct{}
	Terms   relatedTerms
}

type RelatedPickForTest = relatedPick

var RelatedPickFoundForTest = (*relatedPick).found

func RelatedPickReadyForTest(v *relatedPick) chan struct{} { return v.ready }

func RelatedPickTermsForTest(v *relatedPick) *relatedTerms { return &v.terms }

var RelatedQOpenerForTest = relatedQOpener

var RelatedRawStatusCommentExclusionForTest = relatedRawStatusCommentExclusion

const RelatedReasonMeaningFailedForTest = relatedReasonMeaningFailed

const RelatedReasonMeaningTimeoutForTest = relatedReasonMeaningTimeout

const RelatedReasonSearchFailedForTest = relatedReasonSearchFailed

type RelatedRecordFieldsForTest struct {
	CrossProject crossProjectOutcome
	Project      string
	Terms        []string
}

type RelatedRecordForTest = relatedRecord

func RelatedRecordReasonForTest(v *relatedRecord) string { return v.reason }

const RelatedRecordTimeoutForTest = relatedRecordTimeout

const RelatedSearchFailedMissingForTest = relatedSearchFailedMissing

func RelatedStageCrossForTest(v *relatedStage) <-chan []displaymodel.SearchResult { return v.cross }

type RelatedStageForTest = relatedStage

func RelatedStageLegForTest(v *relatedStage) *crossProjectLeg { return v.leg }

func RelatedStageReasonForTest(v *relatedStage) string { return v.reason }

func RelatedStatementExcludingForTest(v *relatedStatement) string { return v.excluding }

const RelatedTermsSQLForTest = relatedTermsSQL

const RelatedWriteSearchBudgetForTest = relatedWriteSearchBudget

var RunBM25CountsFillOnForTest = runBM25CountsFillOn

var RunMeaningVectorIndexPassForTest = runMeaningVectorIndexPass

var RunMeaningVectorsFillOnForTest = runMeaningVectorsFillOn

var RunSearchIndexBuildOnForTest = runSearchIndexBuildOn

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

var RunSearchWordCountsFillOnForTest = runSearchWordCountsFillOn

var ScanBM25ReadForTest = scanBM25Read

const SearchAfterPageBoundForTest = searchAfterPageBound

var SearchAsOfEditedAtForTest = searchAsOfEditedAt

var SearchAsOfEntryIssueAtCutForTest = searchAsOfEntryIssueAtCut

var SearchAsOfIssueStatusForTest = searchAsOfIssueStatus

var SearchAsOfKeywordLegsForTest = searchAsOfKeywordLegs

var SearchAsOfKeywordQueryForTest = searchAsOfKeywordQuery

var SearchAsOfLiteralForTest = searchAsOfLiteral

var SearchAsOfMeaningQueryForTest = searchAsOfMeaningQuery

var SearchAsOfMeaningScopedQueryForTest = searchAsOfMeaningScopedQuery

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

var SearchBM25CountArgumentsForTest = searchBM25CountArguments

var SearchBM25CountSQLForTest = searchBM25CountSQL

func SearchBM25DepthsCandidatesForTest(v *searchBM25Depths) *int { return &v.candidates }

func SearchBM25DepthsCutoffForTest(v *searchBM25Depths) *int { return &v.cutoff }

type SearchBM25DepthsForTest = searchBM25Depths

func SearchBM25DepthsRescoreForTest(v *searchBM25Depths) *int { return &v.rescore }

var SearchBM25FiltersForTest = searchBM25Filters

const SearchBM25IndexForTest = searchBM25Index

var SearchBM25KindIndexForTest = searchBM25KindIndex

var SearchBM25LabelForTest = searchBM25Label

const SearchBM25NameIndexForTest = searchBM25NameIndex

var SearchBM25NameQueryForTest = searchBM25NameQuery

const SearchBM25NarrowForTest = searchBM25Narrow

const SearchBM25NewestIndexForTest = searchBM25NewestIndex

var SearchBM25OwnerFilterForTest = searchBM25OwnerFilter

func SearchBM25ParamsCountForTest(v *searchBM25Params) int { return v.count }

var SearchBM25ParamsForForTest = searchBM25ParamsFor

type SearchBM25ParamsForTest = searchBM25Params

func SearchBM25ParamsMustOfForTest(v searchBM25Params) int { return v.must }

func SearchBM25ParamsViewerOfForTest(v searchBM25Params) int { return v.viewer }

var SearchBM25PathForForTest = searchBM25PathFor

type SearchBM25PathForTest = searchBM25Path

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

var SearchBM25ReadArgumentsForTest = searchBM25ReadArguments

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

var SearchBM25ReadPlanResetForTest = searchBM25ReadPlanReset

var SearchBM25ReadPlanSettingsForTest = searchBM25ReadPlanSettings

var SearchBM25ReadSQLForTest = searchBM25ReadSQL

var SearchBM25TermsScoreForTest = searchBM25TermsScore

var SearchBM25TextScoreForTest = searchBM25TextScore

var SearchBM25TitleTestsForTest = searchBM25TitleTests

const SearchBM25WideForTest = searchBM25Wide

const SearchBM25WideShareForTest = searchBM25WideShare

const SearchBuiltinPathForTest = searchBuiltinPath

var SearchClientConnectionCheckForTest = searchClientConnectionCheck

var SearchConditionWordsBudgetLiteralForTest = searchConditionWordsBudgetLiteral

const SearchConditionWordsFunctionForTest = searchConditionWordsFunction

const SearchCountWorkMemForTest = searchCountWorkMem

const SearchCountWorkMemSizeForTest = searchCountWorkMemSize

const SearchDegradedMetricForTest = searchDegradedMetric

const SearchDocumentKindForTest = searchDocumentKind

const SearchEmbedBudgetForTest = searchEmbedBudget

type SearchEmbedCallForTest = searchEmbedCall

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

const SearchHeadlineSelectSQLForTest = searchHeadlineSelectSQL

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

const SearchNoKindForTest = searchNoKind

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

var SearchParametersBm25CountForTest = searchParameters.bm25Count

var SearchParametersBm25ReadForTest = searchParameters.bm25Read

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

func SearchParametersWhoForTest(v *searchParameters) *model.Actor { return &v.who }

const SearchPartsGateSQLForTest = searchPartsGateSQL

type SearchPipelineInputsForTest = searchPipelineInputs

var SearchPipelineInputsOfForTest = searchPipelineInputsOf

var SearchPipelineVersionForTest = searchPipelineVersion

const SearchPipelineVersionHexForTest = searchPipelineVersionHex

type SearchProjectScopeForTest = searchProjectScope

type SearchQuerierForTest = searchQuerier

func SearchReadingWordsOfForTest(v searchReading) []string { return v.words }

var SearchReadsAfterPageForTest = searchReads.afterPage

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

type SearchRecordReadForTest = searchRecordRead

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

func SearchStatementsBm25ReadForTest(v *searchStatements) [2]string { return v.bm25Read }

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

type SearchTermStatsSkipForTest = searchTermStatsSkip

const SearchTimeoutFallbackBudgetForTest = searchTimeoutFallbackBudget

func SearchTraceDegradedCauseForTest(v *searchTrace) *string { return &v.degradedCause }

var SearchTraceEmbedCallsForTest = (*searchTrace).embedCalls

var SearchTraceEndStatementForTest = (*searchTrace).endStatement

type SearchTraceFieldsForTest struct {
	Id string
}

func SearchTraceHttpStatusForTest(v *searchTrace) **int { return &v.httpStatus }

func SearchTraceIdForTest(v *searchTrace) string { return v.id }

var SearchTraceNoteEmbeddingForTest = (*searchTrace).noteEmbedding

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

var ServerDuplicateGateForTest = (*server).duplicateGate

var ServerEmbedQueryBoundedForTest = (*server).embedQueryBounded

var ServerInsertSearchRecordForTest = (*server).insertSearchRecord

func ServerKeepLosingKeywordReadForTest(v *server) *bool { return &v.keepLosingKeywordRead }

var ServerMeaningSearchSlotsForTest = (*server).meaningSearchSlots

var ServerMeaningSlotWaitBoundForTest = (*server).meaningSlotWaitBound

func ServerMeaningStatementBoundForTest(v *server) *time.Duration { return &v.meaningStatementBound }

func ServerNearCopyRowIDForTest(v *server) *func() string { return &v.nearCopyRowID }

var ServerQueryEmbeddersForTest = (*server).queryEmbedders

var ServerReadAfterPageForTest = (*server).readAfterPage

var ServerRecordRelatedChecksForTest = (*server).recordRelatedChecks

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

func ServerSearchDegradedForTest(v *server) **metrics.Counter { return &v.searchDegraded }

var ServerSearchReadForTest = (*server).searchRead

func ServerSearchReadSettledForTest(v *server) *atomic.Pointer[store.SearchRead] {
	return &v.searchReadSettled
}

var ServerSearchReadsForTest = (*server).searchReads

func ServerSearchScannedForTest(v *server) *func(displaymodel.SearchResponse) {
	return &v.searchScanned
}

type ServerSearchStateFieldsForTest struct {
	CutStatementBound      time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	SearchFallbackBudget   time.Duration
}

var ServerStatementBoundForTest = (*server).statementBound

var ServerStoreSearchRecordForTest = (*server).storeSearchRecord

var ServerWriteNearCopyCheckForTest = (*server).writeNearCopyCheck

const SuggestionOtherProjectCountForTest = suggestionOtherProjectCount

var SweepSearchRecordsForTest = sweepSearchRecords

var WindowItemUUIDForTest = windowItemUUID

var WithSearchTraceForTest = withSearchTrace
