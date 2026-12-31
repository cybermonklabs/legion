//go:build testhooks

package core

import (
	"cmp"
	"context"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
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

var ScanKeywordListForTest = scanKeywordList

const SearchEngineReadingForTest = searchEngineReadingSQL

type SearchKeywordListsForTest = searchKeywordLists

const (
	SearchKindListsForTest          = searchKindLists
	SearchKindListsByOwnRowsForTest = searchKindListsByOwnRows
	SearchOneKeywordListForTest     = searchOneKeywordList
)

var ServerSearchKeywordListsForTest = (*Server).searchKeywordLists

type SearchKeywordListDepthsForTest struct {
	Rows, Scan, KindRows, KindScan, Looked int
	Again                                  bool
}

func SearchKeywordListReadSQLForTest(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths SearchKeywordListDepthsForTest) (string, bool) {
	return searchKeywordListReadSQL(projects, window, kinds, missing, path, depths.depths(), searchQueryParts{words: true, conditions: true}, searchKeywordListLookup{total: true})
}

func (d SearchKeywordListDepthsForTest) depths() searchKeywordListDepths {
	return searchKeywordListDepths{rows: d.Rows, scan: d.Scan, kindRows: d.KindRows, kindScan: d.KindScan, looked: cmp.Or(d.Looked, searchBM25ConditionCandidateLimit), again: d.Again}
}

var (
	SearchKeywordListReaderLabelForTest    = searchKeywordListReaderLabel
	SearchKeywordListReaderProjectsForTest = searchKeywordListReaderProjects
)

var SearchKeywordListScoreForTest = searchKeywordListScore

var SearchKeywordListOwnTextScoreForTest = searchKeywordListOwnTextScore

var SearchKeywordListOwnProbesForTest = searchKeywordListOwnProbes

var SearchKeywordListExactForTest = searchKeywordListExact

var SearchKeywordListCountedForTest = searchKeywordListCounted(searchKeywordListItemText)

var SearchKeywordListLengthStepsForTest = searchKeywordListLengthSteps

const SearchKeywordListLengthsForTest = searchKeywordListLengths

var SearchKeywordListLengthOfForTest = searchKeywordListLengthOf

var SearchKeywordListUnseenForTest = searchKeywordListUnseen(searchBM25ProbeName)

const SearchKeywordListRowsReachedForTest = searchKeywordListRowsReached

const SearchKeywordListReadOrderForTest = searchKeywordListReadOrder

const (
	SearchKeywordListScanForTest = searchKeywordListScan
)

func SearchStatementTextsForTest(kinds SearchKinds, missing store.SearchIndexSet, builtin bool, lists searchKeywordLists) (reads, keywordPages, meaningPages []string) {
	set := kinds.statementsAround(missing, builtin, lists)
	for _, texts := range [][searchBM25Paths]string{set.bm25Read, set.bm25ReadSeveral, set.bm25ReadUntil, set.bm25ReadSeveralUntil} {
		reads = append(reads, texts[:]...)
	}
	for _, texts := range set.builtinRead {
		reads = append(reads, texts[:]...)
	}
	reads = append(reads, set.bm25Count, set.bm25CountSeveral, set.bm25CountUntil, set.bm25CountSeveralUntil)
	for _, pages := range []*searchStatements{set, set.exactNumber} {
		if pages == nil {
			continue
		}
		keywordPages = append(keywordPages, pages.keyword, pages.keywordSeveral, pages.keywordUntil, pages.keywordSeveralUntil)
		for _, forms := range []*searchMeaningForms{&pages.searchMeaningForms, pages.bound} {
			for _, form := range forms.forms() {
				meaningPages = append(meaningPages, *form.text)
			}
		}
	}
	return reads, keywordPages, meaningPages
}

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

var SearchBM25CountLabelForTest = searchBM25CountLabel

var SearchBM25LabelForTest = searchBM25Label

var SearchBM25NameQueryForTest = searchBM25NameQuery

const SearchBM25NewestIndexForTest = searchBM25NewestIndex

var SearchBM25OwnerFilterForTest = searchBM25OwnerFilter

var SearchBM25OwnerFilterOfForTest = searchBM25OwnerFilterOf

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

func SearchBM25ReadPathForTest(v *searchBM25Read) string { return v.path }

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

var SearchStatementsByKindsForTest = &searchStatementsByKinds[searchKindLists]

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

var SearchStepClockEndEmbeddingForTest = searchStepClock.endEmbedding

var SearchStepClockEndForTest = searchStepClock.end

type SearchStepClockFieldsForTest struct {
	Name    string
	Started time.Time
}

func SearchStepClockFinishBM25ForTest(step searchStepClock, ctx context.Context, err error, path string) {
	step.finishBM25(ctx, err, path)
}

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

const SearchStepAsksAtCutForTest = searchStepAsksAtCut

const SearchStepDisplayForTest = searchStepDisplay

var ServerSearchAsksAtTheCutForTest = (*Server).searchAsksAtTheCut

var SearchTraceEndStatementForTest = (*SearchTrace).endStatement

type SearchTraceFieldsForTest struct {
	Id string
}

func SearchTraceHttpStatusForTest(v *SearchTrace) **int { return &v.HttpStatus }

var SearchTraceNoteShapeForTest = (*SearchTrace).noteShape

var SearchTraceNoteVectorSetForTest = (*SearchTrace).noteVectorSet

var SearchTraceRecordIDForTest = (*SearchTrace).RecordID

var SearchTraceSettleForTest = (*SearchTrace).settle

var SearchTraceStartBM25ForTest = (*SearchTrace).startBM25

var SearchTraceStartForTest = (*SearchTrace).start

var SearchTraceStartStatementForTest = (*SearchTrace).startStatement

func SearchTraceStatementForTest(v *SearchTrace) *searchStepClock { return &v.statement }

func SearchTraceStepsForTest(v *SearchTrace) []SearchStep { return v.steps }

func AppendSearchTraceStepsForTest(v *SearchTrace, steps ...SearchStep) {
	v.steps = append(v.steps, steps...)
}

var SearchTraceTakeForTest = (*SearchTrace).take

func SearchTraceTotalUSForTest(v *SearchTrace) *int64 { return &v.TotalUS }

const SearchUntilForTest = searchUntil

const SearchViewerForTest = searchViewer

const SearchWindowCandidatesForTest = searchWindowCandidates

func SearchWindowLimitForTest() *string { return &searchWindowLimit }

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

func ReadRelatedTermCountsForTest(
	ctx context.Context, q relatedTermReader, project string, lexemes []string, exclude relatedExclusion,
	viewer model.Viewer,
) (int, map[string]int, error) {
	counts, err := readRelatedTermCounts(ctx, q, project, lexemes, exclude, viewer)
	return counts.items, counts.df, err
}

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
	RelatedTermCountsSQLForTest              = relatedTermCountsSQL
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

func FillRecordReadLastForTest(v *fillRecordRead) *atomic.Int32 { return &v.last }

func FillRecordReadRereadAtForTest(v *fillRecordRead) *atomic.Int64 { return &v.rereadAt }

var FillRecordReadStateForTest = (*fillRecordRead).state

func MeaningFilteredBudgetAllowanceForTest(v *meaningFilteredBudget) *time.Duration {
	return &v.allowance
}

func MeaningFilteredBudgetExactWindowsForTest(v *meaningFilteredBudget) *int64 {
	return &v.exactWindows
}

func MeaningFilteredBudgetPassFractionForTest(v *meaningFilteredBudget) *float64 {
	return &v.passFraction
}

func MeaningFilteredBudgetPassRowsForTest(v *meaningFilteredBudget) *int64 { return &v.passRows }

func MeaningFilteredEventGraphForTest(v *meaningFilteredEvent) string { return v.graph }

func MeaningFilteredEventOutcomeForTest(v *meaningFilteredEvent) meaningFilteredOutcome {
	return v.outcome
}

func MeaningFilteredEventPathForTest(v *meaningFilteredEvent) meaningFilteredPath { return v.path }

func MeaningFilteredEventPreparationForTest(v *meaningFilteredEvent) time.Duration {
	return v.preparation
}

func MeaningFilteredEventProjectForTest(v *meaningFilteredEvent) string { return v.project }

func MeaningFilteredEventStartedForTest(v *meaningFilteredEvent) bool { return v.started }

func MeaningItemArmFieldForTest(v *meaningItem) *meaningVectorArmKind { return v.arm }

var MeaningItemArmStatementForTest = meaningItemArm.statement

func MeaningItemColdForTest(v *meaningItem) bool { return v.cold }

func MeaningItemCopiesForTest(v *meaningItem) int64 { return v.copies }

func MeaningItemKindFieldForTest(v *meaningItem) meaningItemKind { return v.kind }

var MeaningItemReadsForTest = (*meaningItem).reads

func MeaningItemSeenColdForTest(v *meaningItemSeen) bool { return v.cold }

func MeaningItemSeenConnForTest(v *meaningItemSeen) int { return v.conn }

func MeaningItemSeenFilteredForTest(v *meaningItemSeen) meaningFilteredPath { return v.filtered }

func MeaningItemSeenGraphForTest(v *meaningItemSeen) string { return v.graph }

func MeaningItemSeenKindForTest(v *meaningItemSeen) meaningItemKind { return v.kind }

func MeaningItemSeenProjectsForTest(v *meaningItemSeen) []string { return v.projects }

func MeaningItemSeenRoleForTest(v *meaningItemSeen) meaningRole { return v.role }

func MeaningItemSeenShareForTest(v *meaningItemSeen) time.Duration { return v.share }

func MeaningItemStatementSqlForTest(v *meaningItemStatement) string { return v.sql }

func MeaningItemStatementUnreadForTest(v *meaningItemStatement) []int { return v.unread }

var MeaningPrewarmPassSessionForTest = (*meaningPrewarmPass).session

func MeaningQueueArmsFieldForTest(v *meaningQueue) []*meaningVectorArmKind { return v.arms }

var MeaningQueueBuildForTest = (*meaningQueue).build

func MeaningQueueCancelsForTest(v *meaningQueue) *[]context.CancelFunc { return &v.cancels }

func MeaningQueueChangedForTest(v *meaningQueue) **sync.Cond { return &v.changed }

func MeaningQueueColdSpentForTest(v *meaningQueue) *time.Duration { return &v.coldSpent }

var MeaningQueueColdTimeoutForTest = (*meaningQueue).coldTimeout

var MeaningQueueDegradedForTest = (*meaningQueue).degraded

func MeaningQueueHelpersHeldForTest(v *meaningQueue) *atomic.Int64 { return &v.helpersHeld }

var MeaningQueueItemArgumentsForTest = (*meaningQueue).itemArguments

var MeaningQueueJoinForTest = (*meaningQueue).join

// MeaningQueueMarkMovedForTest runs the look of a search over projects that lost its first reader,
// on the search's transaction tx, and returns the causes it marks the page with.
func MeaningQueueMarkMovedForTest(ctx context.Context, s *Server, tx pgx.Tx, projects []string, deadline time.Time) []string {
	q := s.newMeaningQueue(SearchParameters{}, nil, projects, deadline, "", nil)
	q.reader, q.readerReleased = meaningFirstHelper, true
	q.markMoved(ctx, tx)
	return q.degraded()
}

var MeaningQueueMergeForTest = (*meaningQueue).merge

func MeaningQueueMuForTest(v *meaningQueue) *sync.Mutex { return &v.mu }

var MeaningQueueNextForTest = (*meaningQueue).next

var MeaningQueueOpenHelperForTest = (*meaningQueue).openHelper

var MeaningQueueQueueForTest = (*meaningQueue).queue

var MeaningQueueRecordColdDropsForTest = (*meaningQueue).recordColdDrops

var MeaningQueueRecordForTest = (*meaningQueue).record

var MeaningQueueRecordHelpersForTest = (*meaningQueue).recordHelpers

var MeaningQueueRecordRoundsForTest = (*meaningQueue).recordRounds

var MeaningQueueRunItemForTest = (*meaningQueue).runItem

func MeaningQueueRunningForTest(v *meaningQueue) *int { return &v.running }

var MeaningQueueSetVectorForTest = (*meaningQueue).setVector

var MeaningQueueSettleForTest = (*meaningQueue).settle

func MeaningQueueSharedForTest(v *meaningQueue) []*meaningItem { return v.shared }

var MeaningQueueStatementForTest = (*meaningQueue).statement

var MeaningQueueStopForTest = (*meaningQueue).stop

var MeaningQueueTimingHoldForTest = (*meaningQueue).timingHold

func MeaningQueueWaitForTest(v *meaningQueue) *sync.WaitGroup { return &v.wait }

var MeaningQueueWalkDepthForTest = (*meaningQueue).walkDepth

var MeaningQueueWalkSearchForTest = (*meaningQueue).walkSearch

func MeaningSessionReadBlocksForTest(v *meaningSessionRead) int64 { return v.blocks }

func MeaningSessionReadProbeBytesForTest(v *meaningSessionRead) int64 { return v.probeBytes }

func MeaningSessionReadReadBytesForTest(v *meaningSessionRead) int64 { return v.readBytes }

func MeaningSessionReadReadTimeForTest(v *meaningSessionRead) time.Duration { return v.readTime }

func MeaningSessionReadReadsUnavailableForTest(v *meaningSessionRead) error {
	return v.readsUnavailable
}

func MeaningSessionReadSessionForTest(v *meaningSessionRead) int { return v.session }

func MeaningSessionReadWindowsForTest(v *meaningSessionRead) int64 { return v.windows }

func MeaningVectorArmKindGraphForTest(v *meaningVectorArmKind) store.MeaningGraphKind { return v.graph }

func MeaningVectorArmKindKindForTest(v *meaningVectorArmKind) string { return v.kind }

func MeaningVectorArmKindNameForTest(v *meaningVectorArmKind) string { return v.name }

var MeaningVectorParamsNextForTest = meaningVectorParams.next

func MeaningVectorResidencyClockForTest(v *MeaningVectorResidency) *clock.Clock { return &v.clock }

func MeaningVectorResidencyPassBudgetForTest(v *MeaningVectorResidency) *int64 { return &v.passBudget }

var MeaningVectorResidencyPassForTest = (*MeaningVectorResidency).pass

func MeaningVectorResidencyPrewarmForTest(v *MeaningVectorResidency) *MeaningVectorPrewarm {
	return &v.prewarm
}

type LostMeaningTransactionFieldsForTest struct {
	Err error
}

func NewLostMeaningTransactionForTest(f LostMeaningTransactionFieldsForTest) *lostMeaningTransaction {
	return &lostMeaningTransaction{err: f.Err}
}

type MeaningConnStateFieldsForTest struct {
	Role meaningRole
}

func NewMeaningConnStateForTest(f MeaningConnStateFieldsForTest) *meaningConnState {
	return &meaningConnState{role: f.Role}
}

type MeaningFilteredBudgetFieldsForTest struct {
	Allowance    time.Duration
	PassFraction float64
	PassRows     int64
	ExactWindows int64
}

func NewMeaningFilteredBudgetForTest(f MeaningFilteredBudgetFieldsForTest) *meaningFilteredBudget {
	return &meaningFilteredBudget{allowance: f.Allowance, passFraction: f.PassFraction, passRows: f.PassRows, exactWindows: f.ExactWindows}
}

type MeaningItemFieldsForTest struct {
	Kind    meaningItemKind
	Arm     *meaningVectorArmKind
	Project string
	Copies  int64
	Cold    bool
}

func NewMeaningItemForTest(f MeaningItemFieldsForTest) *meaningItem {
	return &meaningItem{kind: f.Kind, arm: f.Arm, project: f.Project, copies: f.Copies, cold: f.Cold}
}

type MeaningItemAnswerFieldsForTest struct {
	Flag bool
	Rows string
	Held bool
}

func NewMeaningItemAnswerForTest(f MeaningItemAnswerFieldsForTest) *meaningItemAnswer {
	return &meaningItemAnswer{flag: f.Flag, rows: f.Rows, held: f.Held}
}

type MeaningItemArmFieldsForTest struct {
	Arm       *meaningVectorArmKind
	Opener    string
	Window    searchWindow
	Seen      int
	Cut       string
	Projected string
}

func NewMeaningItemArmForTest(f MeaningItemArmFieldsForTest) *meaningItemArm {
	return &meaningItemArm{arm: f.Arm, opener: f.Opener, window: f.Window, seen: f.Seen, cut: f.Cut, projected: f.Projected}
}

type MeaningPrewarmPassFieldsForTest struct {
	Budget int64
	Queue  []meaningPrewarmWork
}

func NewMeaningPrewarmPassForTest(f MeaningPrewarmPassFieldsForTest) *meaningPrewarmPass {
	return &meaningPrewarmPass{budget: f.Budget, queue: f.Queue}
}

type MeaningPrewarmWorkFieldsForTest struct {
	Relation *meaningRelationWork
}

func NewMeaningPrewarmWorkForTest(f MeaningPrewarmWorkFieldsForTest) *meaningPrewarmWork {
	return &meaningPrewarmWork{relation: f.Relation}
}

type MeaningQueueFieldsForTest struct {
	S *Server
}

func NewMeaningQueueForTest(f MeaningQueueFieldsForTest) *meaningQueue {
	return &meaningQueue{s: f.S}
}

type MeaningRelationWorkFieldsForTest struct {
	MeaningPrewarmRelation store.MeaningPrewarmRelation
	Open                   map[int64]bool
}

func NewMeaningRelationWorkForTest(f MeaningRelationWorkFieldsForTest) *meaningRelationWork {
	return &meaningRelationWork{MeaningPrewarmRelation: f.MeaningPrewarmRelation, open: f.Open}
}

type MeaningSettingFieldsForTest struct {
	Name    string
	Value   string
	Restore string
}

func NewMeaningSettingForTest(f MeaningSettingFieldsForTest) *meaningSetting {
	return &meaningSetting{name: f.Name, value: f.Value, restore: f.Restore}
}

type MeaningSliceFieldsForTest struct {
	Arm     *meaningVectorArmKind
	Project string
	Reach   store.MeaningReach
}

func NewMeaningSliceForTest(f MeaningSliceFieldsForTest) *meaningSlice {
	return &meaningSlice{arm: f.Arm, project: f.Project, reach: f.Reach}
}

type MeaningVectorArmKindFieldsForTest struct {
	Name                string
	Kind                string
	Selection           string
	Live                func(credential string) string
	Readable            string
	Filters             func(window searchWindow) string
	Projection          string
	ExactWhenUnwalkable bool
	ExactWhenShort      bool
	AtCut               func(cut string, credential string) string
	Graph               store.MeaningGraphKind
}

func NewMeaningVectorArmKindForTest(f MeaningVectorArmKindFieldsForTest) *meaningVectorArmKind {
	return &meaningVectorArmKind{name: f.Name, kind: f.Kind, selection: f.Selection, live: f.Live, readable: f.Readable, filters: f.Filters, projection: f.Projection, exactWhenUnwalkable: f.ExactWhenUnwalkable, exactWhenShort: f.ExactWhenShort, atCut: f.AtCut, graph: f.Graph}
}

type MeaningVectorParamsFieldsForTest struct {
	First int
}

func NewMeaningVectorParamsForTest(f MeaningVectorParamsFieldsForTest) *meaningVectorParams {
	return &meaningVectorParams{first: f.First}
}

type RelatedMeaningSlotFieldsForTest struct {
	Slots meaningSlots
}

func NewRelatedMeaningSlotForTest(f RelatedMeaningSlotFieldsForTest) *relatedMeaningSlot {
	return &relatedMeaningSlot{slots: f.Slots}
}

var QueryEmbeddingCollectForTest = (*queryEmbedding).collect

var QueryEmbeddingVectorForForTest = (*queryEmbedding).vectorFor

var RelatedMeaningSlotTakeForTest = (*relatedMeaningSlot).take

func SearchMeaningFormsMeaningEveryForTest(v *searchMeaningForms) string { return v.meaningEvery }

func SearchMeaningFormsMeaningScopedForTest(v *searchMeaningForms) string { return v.meaningScoped }

var SearchParametersBoundClockForTest = SearchParameters.boundClock

func SearchStatementsBoundForTest(v *searchStatements) *searchMeaningForms { return v.bound }

func SearchStatementsSearchMeaningFormsForTest(v *searchStatements) *searchMeaningForms {
	return &v.searchMeaningForms
}

func SearchTraceIdForTest(v *SearchTrace) string { return v.id }

var SearchTraceNoteDegradedForTest = (*SearchTrace).noteDegraded

var ServerMeaningGraphKindOfForTest = (*Server).meaningGraphKindOf

var ServerMeaningVectorArmsFillForTest = (*Server).meaningVectorArmsFill

var ServerMeaningVectorsFillOnForTest = (*Server).meaningVectorsFillOn

var ServerNewMeaningQueueForTest = (*Server).newMeaningQueue

var ServerSearchFallbackAllowanceForTest = (*Server).searchFallbackAllowance

var ServerStartQueryEmbeddingForTest = (*Server).startQueryEmbedding

var AnswersByKeywordsForTest = answersByKeywords

var CrossProjectDropReasonForTest = crossProjectDropReason

var ErrMeaningSlotWaitForTest = errMeaningSlotWait

const FillDoneForTest = fillDone

const FillNotDoneForTest = fillNotDone

type FillRecordReadForTest = fillRecordRead

const FillRecordRereadForTest = fillRecordReread

type FillStateForTest = fillState

const FillUnreadForTest = fillUnread

var MeaningArmColumnNamesForTest = meaningArmColumnNames

var MeaningArmsBoundSQLForTest = meaningArmsBoundSQL

const MeaningArmsExportSQLForTest = meaningArmsExportSQL

const MeaningArmsLockWaitForTest = meaningArmsLockWait

var MeaningArmsUnreadSQLForTest = meaningArmsUnreadSQL

const MeaningCandidatesItemForTest = meaningCandidatesItem

const MeaningCodeItemForTest = meaningCodeItem

const MeaningColdBudgetForTest = meaningColdBudget

const MeaningConn0ForTest = meaningConn0

const MeaningExactItemForTest = meaningExactItem

type MeaningFilteredBudgetForTest = meaningFilteredBudget

var MeaningFilteredBudgetsForTest = meaningFilteredBudgets

const MeaningFilteredCodeForTest = meaningFilteredCode

const MeaningFilteredCommentAllowanceForTest = meaningFilteredCommentAllowance

const MeaningFilteredCommentPassFractionForTest = meaningFilteredCommentPassFraction

const MeaningFilteredCompleteForTest = meaningFilteredComplete

const MeaningFilteredDocumentAllowanceForTest = meaningFilteredDocumentAllowance

const MeaningFilteredDocumentPassFractionForTest = meaningFilteredDocumentPassFraction

type MeaningFilteredEventForTest = meaningFilteredEvent

const MeaningFilteredFallbackForTest = meaningFilteredFallback

const MeaningFilteredFirstSearchForTest = meaningFilteredFirstSearch

const MeaningFilteredIndexesMissingForTest = meaningFilteredIndexesMissing

const MeaningFilteredKeptForTest = meaningFilteredKept

type MeaningFilteredOutcomeForTest = meaningFilteredOutcome

const MeaningFilteredPassForTest = meaningFilteredPass

type MeaningFilteredPathForTest = meaningFilteredPath

const MeaningFilteredRowBoundForTest = meaningFilteredRowBound

const MeaningFilteredTimedOutForTest = meaningFilteredTimedOut

const MeaningFilteredWalkForTest = meaningFilteredWalk

const MeaningFirstHelperForTest = meaningFirstHelper

var MeaningGraphCurrentSQLForTest = meaningGraphCurrentSQL

var MeaningGraphKindForTest = meaningGraphKind

type MeaningItemForTest = meaningItem

type MeaningItemKindForTest = meaningItemKind

var MeaningItemMarkerForTest = meaningItemMarker

const MeaningItemReleaseForTest = meaningItemRelease

const MeaningItemSavepointForTest = meaningItemSavepoint

type MeaningItemSeenForTest = meaningItemSeen

const MeaningKeptItemForTest = meaningKeptItem

const MeaningOtherHelperForTest = meaningOtherHelper

var MeaningPageBindingsForTest = meaningPageBindings

const MeaningPassItemForTest = meaningPassItem

type MeaningPrewarmWorkForTest = meaningPrewarmWork

var MeaningQueueArmsForTest = meaningQueueArms

type MeaningQueueForTest = meaningQueue

const MeaningQueueHelpersForTest = meaningQueueHelpers

type MeaningRoleForTest = meaningRole

type MeaningRowForTest = meaningRow

type MeaningSettingForTest = meaningSetting

const MeaningShareReserveForTest = meaningShareReserve

const MeaningShortItemForTest = meaningShortItem

type MeaningSliceForTest = meaningSlice

type MeaningVectorArmKindForTest = meaningVectorArmKind

func MeaningVectorArmKindsForTest() *[]*meaningVectorArmKind { return &meaningVectorArmKinds }

var MeaningVectorAskArmForTest = meaningVectorAskArm

func MeaningVectorDocumentArmForTest() *meaningVectorArmKind { return &meaningVectorDocumentArm }

var MeaningVectorFormArmsForTest = meaningVectorFormArms

const MeaningVectorGraphsGateForTest = meaningVectorGraphsGate

var MeaningVectorIssueArmForTest = meaningVectorIssueArm

const MeaningVectorLocksSQLForTest = meaningVectorLocksSQL

var MeaningVectorMessageArmForTest = meaningVectorMessageArm

const MeaningVectorPrewarmEveryForTest = meaningVectorPrewarmEvery

var MeaningVectorReachedForTest = meaningVectorReached

var MeaningVectorReadProjectsForTest = meaningVectorReadProjects

const MeaningVectorRowsBatchForTest = meaningVectorRowsBatch

var MeaningWalkBreakEvenVectorsForTest = meaningWalkBreakEvenVectors

const MeaningWalkItemForTest = meaningWalkItem

var MeaningWalkVectorForTest = meaningWalkVector

var RelatedKeywordsOnlyNoteForTest = relatedKeywordsOnlyNote

type RelatedMeaningSlotForTest = relatedMeaningSlot

type SearchColdDropsForTest = searchColdDrops

type SearchHelpersForTest = searchHelpers

var SearchMeaningUnreadBoundForTest = searchMeaningUnreadBound

var SearchOutcomeForTest = searchOutcome

var SearchParamsUnreadForTest = searchParamsUnread

const SearchShapeVectorsForTest = searchShapeVectors

const SearchStepColdDroppedForTest = searchStepColdDropped

const SearchStepCountForTest = searchStepCount

const SearchStepFilteredPassForTest = searchStepFilteredPass

const SearchStepHelpersForTest = searchStepHelpers

const SearchStepPageForTest = searchStepPage

const SearchStepRound1ForTest = searchStepRound1

const SearchStepRound2ForTest = searchStepRound2

const SearchStepSlowestExactForTest = searchStepSlowestExact

const SearchStepSlowestWalkForTest = searchStepSlowestWalk

type SearchWindowForTest = searchWindow

var DuplicateLatestDocumentVectorSQLForTest = duplicateLatestDocumentVectorSQL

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
