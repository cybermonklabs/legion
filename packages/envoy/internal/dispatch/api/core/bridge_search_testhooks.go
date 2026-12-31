//go:build testhooks

package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AskBlockNodeSQLForTest = askBlockNodeSQL

const CrossProjectGraceForTest = crossProjectGrace

var DuplicateEqualLexemesQueryForTest = duplicateEqualLexemesQuery

var ErrSearchWithoutOriginForTest = errSearchWithoutOrigin

var ErrSearchWithoutViewerForTest = errSearchWithoutViewer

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

const NearCopyCheckFailedForTest = nearCopyCheckFailed

var NearCopyCheckUnrecordedForTest = nearCopyCheckUnrecorded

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

func NewRelatedExclusionForTest(f RelatedExclusionFieldsForTest) *relatedExclusion {
	return &relatedExclusion{artifactID: f.ArtifactID, issueKey: f.IssueKey}
}

func NewRelatedPickForTest(f RelatedPickFieldsForTest) *relatedPick {
	return &relatedPick{ready: f.Ready, terms: f.Terms, matched: f.Matched}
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

func PastAnswerLeaveFuncForTest(v *PastAnswer) func(members []string) { return v.leave }

var PlanMessageNodeForTest = PlanMessageNode

var ProjectKeyProblemForTest = ProjectKeyProblem

var ReadSearchQueryForTest = ReadSearchQuery

func ReadyEmbeddingForTest(vector []float32) *queryEmbedding {
	return &queryEmbedding{vector: vector, recorded: true}
}

const RelatedAccessTimedOutForTest = relatedAccessTimedOut

const RelatedCommonFloorForTest = relatedCommonFloor

const SearchWordsParamForTest = searchWordsParam

type RelatedExclusionFieldsForTest struct {
	ArtifactID string
	IssueKey   string
}

type RelatedExclusionForTest = relatedExclusion

var RelatedKeywordStatementForTest = relatedKeywordStatement

const RelatedKeywordsOnlyForTest = RelatedKeywordsOnly

const RelatedMatchBudgetForTest = relatedMatchBudget

const RelatedMeaningAndKeywordsForTest = RelatedMeaningAndKeywords

var RelatedOtherProjectsArgumentsForTest = relatedOtherProjectsArguments

var RelatedOtherProjectsSQLForTest = relatedOtherProjectsSQL

type RelatedPickFieldsForTest struct {
	Ready   chan struct{}
	Matched chan struct{}
	Terms   relatedTerms
}

type RelatedPickForTest = relatedPick

func RelatedPickReadyForTest(v *relatedPick) chan struct{} { return v.ready }

func RelatedPickTermsForTest(v *relatedPick) *relatedTerms { return &v.terms }

const RelatedReasonMeaningTimeoutForTest = RelatedReasonMeaningTimeout

type RelatedRecordForTest = relatedRecord

const RelatedRecordTimeoutForTest = relatedRecordTimeout

const RelatedSearchFailedMissingForTest = relatedSearchFailedMissing

func RelatedStageCrossForTest(v *relatedStage) <-chan []displaymodel.SearchResult { return v.cross }

type RelatedStageForTest = relatedStage

func RelatedStageReasonForTest(v *relatedStage) string { return v.reason }

var RelatedTermsSQLForTest = relatedTermsSQL

var ScanBM25ReadForTest = scanBM25Read

const SearchAccessTestMarkerForTest = searchAccessTestMarker

var SearchAsOfAsksOfProjectForTest = searchAsOfAsksOfProject

var SearchAsOfEditedAtForTest = searchAsOfEditedAt

var SearchAsOfEntryIssueAtCutForTest = searchAsOfEntryIssueAtCut

var SearchAsOfIssueStatusForTest = searchAsOfIssueStatus

var SearchAsOfIssueStatusOfForTest = searchAsOfIssueStatusOf

var SearchAsOfKeywordLegsForTest = searchAsOfKeywordLegs

var SearchAsOfKeywordQueryForTest = searchAsOfKeywordQuery

var SearchAsOfLiteralForTest = searchAsOfLiteral

var SearchAsOfPostFiltersForTest = searchAsOfPostFilters

var SearchAsOfQueryForTest = searchAsOfQuery

const SearchAsOfRankedPageForTest = searchAsOfRankedPage

var SearchAsOfShownForTest = searchAsOfShown

var SearchAsOfTextsForTest = searchAsOfTexts

const SearchAsOfTextsOfProjectForTest = searchAsOfTextsOfProject

var SearchAsOfVersionAtForTest = searchAsOfVersionAt

var SearchAsOfVersionThenForTest = searchAsOfVersionThen

var SearchAsOfVersionsForTest = searchAsOfVersions

var SearchAsOfVisibleItemForTest = searchAsOfVisibleItem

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

func SearchBM25ParamsSeenOfForTest(v searchBM25Params) int { return v.seen }

func SearchBM25ParamsViewerOfForTest(v searchBM25Params) int { return v.viewer }

func SearchBM25ParamsWordsOfForTest(v searchBM25Params) int { return v.words }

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

func SearchBM25ReadPathForTest(v *searchBM25Read) string { return v.path }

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

var SearchEngineOperatorsForTest = searchEngine.Operators

const SearchFallbackEmbedCancelledForTest = SearchFallbackEmbedCancelled

const SearchFallbackEmbedFailedForTest = SearchFallbackEmbedFailed

const SearchFallbackEmbedTimeoutForTest = SearchFallbackEmbedTimeout

const SearchFallbackMeaningTimeoutForTest = SearchFallbackMeaningTimeout

const SearchFallbackNoEmbedderForTest = SearchFallbackNoEmbedder

var SearchFallbackReasonForTest = searchFallbackReason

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

const SearchMessageKindForTest = searchMessageKind

const SearchIssueKindForTest = searchIssueKind

const SearchAskKindForTest = searchAskKind

const SearchNoKindForTest = SearchNoKind

const SearchOneProjectForTest = searchOneProject

var SearchOriginLateralForTest = searchOriginLateral

const SearchOutcomeCanceledForTest = SearchOutcomeCanceled

const SearchOutcomeFailedForTest = SearchOutcomeFailed

const SearchOutcomeOKForTest = SearchOutcomeOK

var SearchOutcomeOfForTest = searchOutcome

const SearchOutcomeTimedOutForTest = SearchOutcomeTimedOut

var SearchOwnIssueKeysForTest = searchOwnIssueKeys

const SearchOwnKeyLeadForTest = searchOwnKeyLead

const SearchOwnWindowCommentWindowsForTest = searchOwnWindowCommentWindows

const SearchOwnWindowDocumentWindowsForTest = searchOwnWindowDocumentWindows

var SearchParamForTest = searchParam

func SearchParametersAuthorForTest(v *SearchParameters) *string { return &v.Author }

var SearchParametersBuiltinReadForTest = SearchParameters.builtinRead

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

func SearchParametersProjectsForTest(v *SearchParameters) *[]string { return &v.Projects }

var SearchParametersQueryReadingForTest = SearchParameters.queryReading

var SearchParametersRanksFirstAtACutForTest = SearchParameters.ranksFirstAtACut

var SearchParametersReadsAuthorItemsForTest = SearchParameters.readsAuthorItems

var SearchParametersReadableProjectsForTest = SearchParameters.readableProjects

func SearchParametersSinceForTest(v *SearchParameters) **time.Time { return &v.Since }

var SearchParametersStatementsForTest = SearchParameters.statements

func SearchParametersStatusForTest(v *SearchParameters) *string { return &v.Status }

func SearchParametersStopWordsOnlyForTest(v *SearchParameters) *bool { return &v.stopWordsOnly }

func SearchParametersUntilForTest(v *SearchParameters) **time.Time { return &v.Until }

func SearchParametersVersionsForTest(v *SearchParameters) **store.TextVersions { return &v.Versions }

func SearchParametersViewerForTest(v *SearchParameters) *model.Viewer { return &v.Viewer }

const SearchPartsGateSQLForTest = searchPartsGateSQL

type SearchProjectScopeForTest = searchProjectScope

var SearchProjectScopeOfReadableForTest = searchProjectScope.ofReadable

type SearchQuerierForTest = searchQuerier

func SearchReadingWordsOfForTest(v searchReading) []string { return v.words }

var SearchRowFiltersForTest = searchRowFilters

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

func SearchStatementsBm25CountSeveralForTest(v *searchStatements) string { return v.bm25CountSeveral }

func SearchStatementsBm25CountSeveralUntilForTest(v *searchStatements) string {
	return v.bm25CountSeveralUntil
}

func SearchStatementsBm25CountUntilForTest(v *searchStatements) string { return v.bm25CountUntil }

func SearchStatementsBm25ReadForTest(v *searchStatements) [searchBM25Paths]string { return v.bm25Read }

func SearchStatementsBuiltinReadForTest(v *searchStatements) [2][2]string { return v.builtinRead }

func SearchStatementsBm25ReadNamesForTest(v *searchStatements) [searchBM25Paths]bool {
	return v.bm25ReadNames
}

func SearchStatementsBm25ReadSeveralForTest(v *searchStatements) [searchBM25Paths]string {
	return v.bm25ReadSeveral
}

func SearchStatementsBm25ReadSeveralUntilForTest(v *searchStatements) [searchBM25Paths]string {
	return v.bm25ReadSeveralUntil
}

func SearchStatementsBm25ReadUntilForTest(v *searchStatements) [searchBM25Paths]string {
	return v.bm25ReadUntil
}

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

const SearchStepBM25ReadForTest = searchStepBM25Read

const SearchStepSecondConnForTest = searchStepSecondConn

const SearchStepWordsReadForTest = searchStepWordsRead

var SearchStepClockEndEmbeddingForTest = searchStepClock.endEmbedding

var SearchStepClockEndForTest = searchStepClock.end

type SearchStepClockFieldsForTest struct {
	Name    string
	Started time.Time
}

var SearchStepClockFinishReadForTest = searchStepClock.finishRead

func SearchStepClockStartedForTest(v *searchStepClock) *time.Time { return &v.started }

const SearchStepEmbedForTest = searchStepEmbed

const SearchStepEmbedWaitForTest = SearchStepEmbedWait

const SearchStepIndexesForTest = searchStepIndexes

const SearchStepKeysForTest = searchStepKeys

const SearchStepKeywordFallbackForTest = searchStepKeywordFallback

const SearchStepMeaningSlotForTest = searchStepMeaningSlot

const SearchStepNumnodeForTest = searchStepNumnode

const SearchStepPostMarksForTest = searchStepPostMarks

const SearchStepStatementForTest = searchStepStatement

var SearchTermItemsSQLForTest = searchTermItemsSQL

const SearchTermModeFullForTest = SearchTermModeFull

const SearchTermModeStepForTest = searchTermModeStep

const SearchTimeoutFallbackBudgetForTest = SearchTimeoutFallbackBudget

const SearchStepDisplayForTest = searchStepDisplay

func LeaveOutAsksAtTheCutForTest(ctx context.Context, pool *store.Pool, results []displaymodel.SearchResult, asks []string, trees bool) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(asks) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	read := queueAsksAtTheCut(batch, asks, cut)
	if err := pool.SendBatchInOneTrip(ctx, batch).Close(); err != nil {
		return err
	}
	read.leaveOut(ctx, results, asks, trees)
	return nil
}

var SearchTraceEndStatementForTest = (*SearchTrace).endStatement

type SearchTraceFieldsForTest struct {
	Id string
}

func SearchTraceHttpStatusForTest(v *SearchTrace) **int { return &v.HttpStatus }

var SearchTraceNoteShapeForTest = (*SearchTrace).noteShape

var SearchTraceNoteVectorSetForTest = (*SearchTrace).noteVectorSet

var SearchTraceRecordIDForTest = (*SearchTrace).RecordID

var SearchTraceSettleForTest = (*SearchTrace).settle

var SearchTraceStartReadForTest = (*SearchTrace).startRead

var SearchTraceStartForTest = (*SearchTrace).start

var SearchTraceStartStatementForTest = (*SearchTrace).startStatement

// SearchAsOfHeldWordsForTest is what a page's statement gets of the words that sql ranks: sql is
// SearchAsOfWordsQueryForTest's text.
func SearchAsOfHeldWordsForTest(ctx context.Context, q store.Queryer, sql string, parameters SearchParameters) (json.RawMessage, error) {
	var words rankedWords
	err := q.QueryRow(ctx, sql, searchAsOfWordsArguments(parameters)...).Scan(&words.standing, &words.bounds, &words.documents)
	return words.encoded(), err
}

func SearchTraceStatementForTest(v *SearchTrace) *searchStepClock { return &v.statement }

func SearchTraceStepsForTest(v *SearchTrace) []SearchStep { return v.steps }

var SearchTraceTakeForTest = (*SearchTrace).take

func SearchTraceTotalUSForTest(v *SearchTrace) *int64 { return &v.TotalUS }

const SearchUntilForTest = searchUntil

const SearchViewerForTest = searchViewer

const SearchWindowCandidatesForTest = searchWindowCandidates

var SearchWindowLimitForTest = searchWindowLimit

type ServerSearchStateFieldsForTest struct {
	CutStatementBound      time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	SearchFallbackBudget   time.Duration
}

const ServiceLoginPrefixForTest = ServiceLoginPrefix

const SuggestionOtherProjectCountForTest = suggestionOtherProjectCount

var WindowItemUUIDForTest = windowItemUUID

var WithSearchTraceForTest = WithSearchTrace

const (
	DropUnheldTermsForTest             = dropUnheldTerms
	HedgeCallFailedLineForTest         = hedgeCallFailedLine
	PriceUnheldTermsForTest            = priceUnheldTerms
	RelatedMeaningExcludingSeenForTest = relatedMeaningExcludingSeen
	RelatedMeaningSeenForTest          = relatedMeaningSeen
	RelatedWriteSearchBudgetForTest    = relatedWriteSearchBudget
	SearchAfterPageBoundForTest        = searchAfterPageBound
	SearchEmbedBudgetForTest           = searchEmbedBudget
	SearchHeadlineSelectSQLForTest     = searchHeadlineSelectSQL
)

type RelatedCandidateForTest = relatedCandidate

type RelatedMatchesForTest = relatedMatches

type SearchEmbedCallForTest = searchEmbedCall

var (
	ChooseRelatedTermsForTest                = chooseRelatedTerms
	DuplicateGateResultNudgeForTest          = duplicateGateResult.nudge
	DuplicateGateResultRefusalsForTest       = duplicateGateResult.refusals
	DuplicateGateTextForTest                 = duplicateGateText
	DuplicateKeyLexemesForTest               = duplicateKeyLexemes
	DuplicateScoreQueryForTest               = duplicateScoreQuery
	FillRelatedItemsForTest                  = fillRelatedItems
	NearCopyDecimalForTest                   = nearCopyDecimal
	PresentSearchTxForTest                   = presentSearchTx
	ReadRelatedTermCountsForTest             = readRelatedTermCounts
	RelatedAskStatesForTest                  = relatedAskStates
	RelatedKeywordMatchesQueryForTest        = relatedKeywordMatchesQuery
	RelatedMatchArgumentsForTest             = relatedMatchArguments
	RelatedMatchKeywordsForTest              = relatedMatchKeywords
	RelatedMatchesArgumentsForTest           = relatedMatches.arguments
	RelatedMeaningScopedExcludingForTest     = relatedMeaningScopedStatement.excluding
	RelatedMeaningScopedQueryForTest         = relatedMeaningScopedStatement.plain
	RelatedOpenerForTest                     = relatedOpener
	RelatedPickFoundForTest                  = (*relatedPick).found
	RelatedRawStatusCommentExclusionForTest  = relatedRawStatusCommentExclusion
	RelatedTermReadOptionsForTest            = relatedTermReadOptions
	RelatedTermSetSQLForTest                 = relatedTermSetSQL
	SearchAsOfMeaningQueryForTest            = searchAsOfMeaningQuery
	SearchAsOfMeaningScopedQueryForTest      = searchAsOfMeaningScopedQuery
	SearchAsOfWordsArgumentsForTest          = searchAsOfWordsArguments
	SearchAsOfWordsQueryForTest              = searchAsOfWordsQuery
	SearchProjectScopeOfOwnedReadableForTest = searchProjectScope.ofOwnedReadable
	SearchReadsAfterPageForTest              = searchReads.afterPage
	SearchTraceEmbedCallsForTest             = (*SearchTrace).embedCalls
	SearchTraceNoteEmbeddingForTest          = (*SearchTrace).noteEmbedding
	ServerDuplicateGateForTest               = (*Server).duplicateGate
	ServerEmbedQueryBoundedForTest           = (*Server).embedQueryBounded
	ServerInsertSearchRecordForTest          = (*Server).insertSearchRecord
	ServerQueryEmbeddersForTest              = (*Server).queryEmbedders
	ServerReadAfterPageForTest               = (*Server).readAfterPage
	ServerReadDuplicateCandidatesForTest     = (*Server).readDuplicateCandidates
	ServerSearchReadForTest                  = (*Server).searchRead
)

func NewRelatedCandidateForTest(term RelatedTermForTest, tf int, quoted string) RelatedCandidateForTest {
	return relatedCandidate{relatedTerm: term, tf: tf, quoted: quoted}
}

func PageItemsAsksForTest(results []displaymodel.SearchResult) []string {
	return pageItemsOf(results).asks
}

func RelatedMatchesIdsForTest(v *relatedMatches) *[]string { return &v.ids }

func RelatedMatchesKindsForTest(v *relatedMatches) *[]string { return &v.kinds }

func RelatedMatchesRanksForTest(v *relatedMatches) *[]float64 { return &v.ranks }

func RelatedRecordReasonForTest(v *relatedRecord) *string { return &v.reason }

func RelatedStageLegForTest(v *relatedStage) *crossProjectLeg { return v.leg }

func SearchTraceDegradedCauseForTest(v *SearchTrace) *string { return &v.degradedCause }

func ServerRecordRelatedCheckForTest(s *Server, ctx context.Context, source suggestionSource, suggestions *displaymodel.Suggestions, project string, terms []string, outcome *asks.CrossProject) {
	s.recordRelatedChecks(ctx, relatedCheckRecord{
		source:      source,
		suggestions: suggestions,
		record:      relatedRecord{project: project, terms: terms, crossProject: outcome},
	})
}

type SearchExactNumberSourceFieldsForTest struct {
	Fields []string
	Id     string
	Kind   string
}

func NewSearchExactNumberSourceForTest(fields SearchExactNumberSourceFieldsForTest) *searchExactNumberSource {
	return &searchExactNumberSource{fields: fields.Fields, id: fields.Id, kind: fields.Kind}
}

var ProjectSearchExactNumberSourcesForTest = projectSearchExactNumberSources

var SearchExactNumberPageSQLForTest = searchExactNumberPageSQL

func SearchExactNumberProjectionIdsForTest(v searchExactNumberProjection) []string { return v.ids }

func SearchExactNumberProjectionKindsForTest(v searchExactNumberProjection) []string { return v.kinds }

func SearchExactNumberProjectionTextsForTest(v searchExactNumberProjection) []string { return v.texts }

type SearchExactNumberSourceForTest = searchExactNumberSource

var SearchExactNumberSourcesSQLForTest = searchExactNumberSourcesSQL

const SearchIssuesAloneForTest = searchIssuesAlone

var SearchKeyProjectReadableSQLForTest = searchKeyProjectReadableSQL

var SearchParametersIssueKeyStatementForTest = SearchParameters.issueKeyStatement

func SearchStatementsExactNumberForTest(v *searchStatements) *searchStatements { return v.exactNumber }

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchItemsWorkerRetryForTest = SearchItemsWorkerRetry
