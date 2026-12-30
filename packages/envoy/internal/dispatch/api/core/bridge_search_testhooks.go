//go:build testhooks

package core

import (
	"context"

	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskSearchTextOfForTest = askSearchTextOf

var ChooseRelatedTermsForTest = chooseRelatedTerms

const CrossProjectGraceForTest = crossProjectGrace

type CrossProjectOutcomeForTest = crossProjectOutcome

type DecisionBlockCheckForTest = decisionBlockCheck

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

const MeaningSearchLimitForTest = MeaningSearchLimit

func MeaningSlotsRelatedWorkForTest(v *meaningSlots) *semaphore.Weighted { return v.relatedWork }

func MeaningSlotsRelatedWorkOfForTest(v meaningSlots) *semaphore.Weighted { return v.relatedWork }

func MeaningSlotsSharedForTest(v *meaningSlots) *semaphore.Weighted { return v.shared }

func MeaningSlotsSharedOfForTest(v meaningSlots) *semaphore.Weighted { return v.shared }

var MeaningStatementAtACutForTest = meaningStatementAtACut

var MeaningStatementForForTest = meaningStatementFor

var MeaningStatementForSeveralForTest = meaningStatementForSeveral

type NearCopyCheckFieldsForTest struct {
	Outcome string
}

func NearCopyCheckRowIdForTest(v *nearCopyCheckRow) string { return v.id }

func NearCopyCheckRowIssueForTest(v *nearCopyCheckRow) *string { return &v.issue }

const NearCopyForcedForTest = NearCopyForced

const NearCopyNotMadeForTest = NearCopyNotMade

const NearCopyNotMadeUnrecordedForTest = NearCopyNotMadeUnrecorded

const NearCopyNudgedForTest = NearCopyNudged

const NearCopyPassedForTest = NearCopyPassed

const NearCopyRecordTimeoutForTest = NearCopyRecordTimeout

const NearCopyRefusedForTest = NearCopyRefused

const NearCopyStageConnectForTest = NearCopyStageConnect

const NearCopyStageScoreForTest = NearCopyStageScore

const NearCopyStageTermsForTest = NearCopyStageTerms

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

func NewSearchStatementsForTest(f SearchStatementsFieldsForTest) *searchStatements {
	return &searchStatements{keyword: f.Keyword, meaningEvery: f.MeaningEvery, meaningJoined: f.MeaningJoined, meaningScoped: f.MeaningScoped}
}

func NewSearchStepClockForTest(f SearchStepClockFieldsForTest) *searchStepClock {
	return &searchStepClock{name: f.Name, started: f.Started}
}

func NewSearchTraceForTest(f SearchTraceFieldsForTest) *SearchTrace {
	return &SearchTrace{id: f.Id}
}

var NewSearchTraceForTest2 = NewSearchTrace

func PageItemsAsksForTest(v *pageItems) []string { return v.asks }

var PageItemsOfForTest = pageItemsOf

type PastAnswerKeyForTest = pastAnswerKey

var PlanMessageNodeForTest = PlanMessageNode

var PresentSearchTxForTest = presentSearchTx

var ProjectKeyProblemForTest = ProjectKeyProblem

var ProjectedSearchSnippetSQLForTest = projectedSearchSnippetSQL

var ReadRelatedTermCountsForTest = readRelatedTermCounts

var ReadSearchQueryForTest = ReadSearchQuery

var ReadyEmbeddingForTest = readyEmbedding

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

type RelatedExclusionFieldsForTest struct {
	ArtifactID string
	IssueKey   string
}

func RelatedInputQuestionForTest(v *RelatedInput) *bool { return &v.Question }

func RelatedInputRecordForTest(v *RelatedInput) *bool { return &v.record }

func RelatedInputSourceForTest(v *RelatedInput) *suggestionSource { return &v.source }

func RelatedInputViewerForTest(v *RelatedInput) func(context.Context) (model.Viewer, error) {
	return v.Viewer
}

var RelatedKeywordStatementForTest = relatedKeywordStatement

const RelatedKeywordsOnlyForTest = RelatedKeywordsOnly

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

const RelatedReasonMeaningFailedForTest = RelatedReasonMeaningFailed

const RelatedReasonMeaningTimeoutForTest = RelatedReasonMeaningTimeout

const RelatedReasonSearchFailedForTest = RelatedReasonSearchFailed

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
}) string {
	return v.name
}

func SearchBM25PlanSettingsValueForTest(v *struct {
	name  string
	value string
}) string {
	return v.value
}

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

const SearchDocumentKindForTest = searchDocumentKind

const SearchEmbedBudgetForTest = searchEmbedBudget

type SearchEmbedCallForTest = searchEmbedCall

const SearchEmbedTimeoutForTest = searchEmbedTimeout

const SearchEmbedWaitReserveForTest = searchEmbedWaitReserve

type SearchEngineFieldsForTest struct {
	Ranked string
}

type SearchEngineForTest = searchEngine

var SearchEngineOperatorsForTest = searchEngine.Operators

const SearchFallbackEmbedCancelledForTest = SearchFallbackEmbedCancelled

const SearchFallbackEmbedFailedForTest = SearchFallbackEmbedFailed

const SearchFallbackEmbedTimeoutForTest = SearchFallbackEmbedTimeout

const SearchFallbackMeaningTimeoutForTest = SearchFallbackMeaningTimeout

const SearchFallbackNoEmbedderForTest = SearchFallbackNoEmbedder

var SearchFallbackReasonForTest = searchFallbackReason

const SearchHeadlineSelectSQLForTest = searchHeadlineSelectSQL

const SearchIssueAboveItsDocumentForTest = searchIssueAboveItsDocument

var SearchKeyFormsForTest = searchKeyForms

var SearchKeysInForTest = searchKeysIn

const SearchKeywordBudgetAtACutForTest = searchKeywordBudgetAtACut

var SearchKeywordFallbackOutcomeForTest = searchKeywordFallbackOutcome

var SearchKindsRankedForTest = SearchKinds.ranked

const SearchListKeywordForTest = searchListKeyword

const SearchListTitleForTest = searchListTitle

var SearchMeaningAskProjectionForTest = searchMeaningAskProjection

var SearchMeaningIssueProjectionForTest = searchMeaningIssueProjection

var SearchMeaningMessageProjectionForTest = searchMeaningMessageProjection

const SearchMeaningUnindexedKindsForTest = searchMeaningUnindexedKinds

const SearchNoKindForTest = SearchNoKind

var SearchOriginLateralForTest = searchOriginLateral

const SearchOutcomeCanceledForTest = SearchOutcomeCanceled

const SearchOutcomeFailedForTest = SearchOutcomeFailed

const SearchOutcomeOKForTest = SearchOutcomeOK

const SearchOutcomeTimedOutForTest = SearchOutcomeTimedOut

var SearchOwnIssueKeysForTest = searchOwnIssueKeys

const SearchOwnKeyLeadForTest = searchOwnKeyLead

const SearchOwnWindowCommentWindowsForTest = searchOwnWindowCommentWindows

const SearchOwnWindowDocumentWindowsForTest = searchOwnWindowDocumentWindows

var SearchParamForTest = searchParam

func SearchParametersAuthorForTest(v *SearchParameters) *string { return &v.Author }

var SearchParametersBm25CountForTest = SearchParameters.bm25Count

var SearchParametersBm25ReadForTest = SearchParameters.bm25Read

var SearchParametersFilteredForTest = SearchParameters.filtered

var SearchParametersKeywordStatementForTest = SearchParameters.keywordStatement

func SearchParametersKeywordsOnlyForTest(v *SearchParameters) *bool { return &v.KeywordsOnly }

func SearchParametersMissingIndexesForTest(v *SearchParameters) *store.SearchIndexSet {
	return &v.missingIndexes
}

var SearchParametersNumberScopeForTest = SearchParameters.numberScope

func SearchParametersOwnKeysForTest(v *SearchParameters) *[]string { return &v.ownKeys }

var SearchParametersProjectArgumentForTest = SearchParameters.projectArgument

func SearchParametersProjectForTest(v *SearchParameters) *string { return &v.Project }

var SearchParametersProjectScopeForTest = SearchParameters.projectScope

var SearchParametersQueryReadingForTest = SearchParameters.queryReading

var SearchParametersRanksFirstAtACutForTest = SearchParameters.ranksFirstAtACut

var SearchParametersReadableProjectsForTest = SearchParameters.readableProjects

func SearchParametersSinceForTest(v *SearchParameters) **time.Time { return &v.Since }

var SearchParametersStatementsForTest = SearchParameters.statements

func SearchParametersStatusForTest(v *SearchParameters) *string { return &v.Status }

func SearchParametersStopWordsOnlyForTest(v *SearchParameters) *bool { return &v.stopWordsOnly }

func SearchParametersUntilForTest(v *SearchParameters) **time.Time { return &v.Until }

func SearchParametersVersionsForTest(v *SearchParameters) **store.TextVersions { return &v.Versions }

func SearchParametersViewerForTest(v *SearchParameters) *model.Viewer { return &v.Viewer }

func SearchParametersWhoForTest(v *SearchParameters) *model.Actor { return &v.Who }

const SearchPartsGateSQLForTest = searchPartsGateSQL

type SearchProjectScopeForTest = searchProjectScope

type SearchQuerierForTest = searchQuerier

func SearchReadingWordsOfForTest(v searchReading) []string { return v.words }

var SearchReadsAfterPageForTest = searchReads.afterPage

var SearchRowKindsForTest = SearchRowKinds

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

const SearchStepEmbedWaitForTest = SearchStepEmbedWait

const SearchStepIndexesForTest = searchStepIndexes

const SearchStepKeysForTest = searchStepKeys

const SearchStepKeywordFallbackForTest = searchStepKeywordFallback

const SearchStepMeaningSlotForTest = searchStepMeaningSlot

const SearchStepNumnodeForTest = searchStepNumnode

const SearchStepPostMarksForTest = searchStepPostMarks

const SearchStepStatementForTest = searchStepStatement

const SearchTermItemsSQLForTest = searchTermItemsSQL

const SearchTermModeFullForTest = SearchTermModeFull

const SearchTermModeStepForTest = searchTermModeStep

const SearchTimeoutFallbackBudgetForTest = SearchTimeoutFallbackBudget

func SearchTraceDegradedCauseForTest(v *SearchTrace) *string { return &v.degradedCause }

var SearchTraceEmbedCallsForTest = (*SearchTrace).embedCalls

var SearchTraceEndStatementForTest = (*SearchTrace).endStatement

type SearchTraceFieldsForTest struct {
	Id string
}

func SearchTraceHttpStatusForTest(v *SearchTrace) **int { return &v.HttpStatus }

func SearchTraceIdForTest(v *SearchTrace) string { return v.id }

var SearchTraceNoteEmbeddingForTest = (*SearchTrace).noteEmbedding

var SearchTraceNoteShapeForTest = (*SearchTrace).noteShape

var SearchTraceNoteVectorSetForTest = (*SearchTrace).noteVectorSet

var SearchTraceRecordIDForTest = (*SearchTrace).RecordID

var SearchTraceSettleForTest = (*SearchTrace).settle

var SearchTraceStartBM25ForTest = (*SearchTrace).startBM25

var SearchTraceStartForTest = (*SearchTrace).start

var SearchTraceStartStatementForTest = (*SearchTrace).startStatement

func SearchTraceStatementForTest(v *SearchTrace) *searchStepClock { return &v.statement }

func SearchTraceStepsForTest(v *SearchTrace) []SearchStep { return v.steps }

var SearchTraceTakeForTest = (*SearchTrace).take

func SearchTraceTotalUSForTest(v *SearchTrace) *int64 { return &v.TotalUS }

const SearchUntilForTest = searchUntil

const SearchWindowCandidatesForTest = searchWindowCandidates

var SearchWindowLimitForTest = searchWindowLimit

type ServerSearchStateFieldsForTest struct {
	CutStatementBound      time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	SearchFallbackBudget   time.Duration
}

const SuggestionOtherProjectCountForTest = suggestionOtherProjectCount

var WindowItemUUIDForTest = windowItemUUID

var WithSearchTraceForTest = WithSearchTrace
