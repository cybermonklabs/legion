//go:build testhooks

package api

import (
	"context"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const Bm25CountsFillLeaseForTest = bm25CountsFillLease

var DrainSearchItemsQueueForTest = drainSearchItemsQueue

var MeaningVectorsPacingPauseForTest = MeaningVectorsPacing.pause

var MisnamedAbsentForTest = misnamedAbsent

var NewSearchIndexCompactionForTest = newSearchIndexCompaction

var ParseSearchKindsForTest = parseSearchKinds

var RefreshEverySearchTermStatsForTest = refreshEverySearchTermStats

var RegisterSearchDegradedForTest = registerSearchDegraded

const RelatedExcludeLimitForTest = relatedExcludeLimit

var RunBM25CountsFillOnForTest = runBM25CountsFillOn

var RunMeaningVectorIndexPassForTest = runMeaningVectorIndexPass

var RunMeaningVectorsFillOnForTest = runMeaningVectorsFillOn

var RunSearchIndexBuildOnForTest = runSearchIndexBuildOn

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

var RunSearchWordCountsFillOnForTest = runSearchWordCountsFillOn

const SearchAuthorMaxForTest = searchAuthorMax

const SearchDegradedMetricForTest = searchDegradedMetric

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

const SearchItemsDrainFailedForTest = searchItemsDrainFailed

const SearchItemsDrainedForTest = searchItemsDrained

var SearchItemsWorkerForTest = searchItemsWorker

const SearchItemsWorkerRetryForTest = searchItemsWorkerRetry

const SearchMaxLimitForTest = searchMaxLimit

type SearchOpenedHitForTest = searchOpenedHit

type SearchPipelineInputsForTest = searchPipelineInputs

var SearchPipelineInputsOfForTest = searchPipelineInputsOf

var SearchPipelineVersionForTest = searchPipelineVersion

const SearchPipelineVersionHexForTest = searchPipelineVersionHex

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

type SearchRecordReadForTest = searchRecordRead

type SearchTermStatsSkipForTest = searchTermStatsSkip

const SearchWordCountsFillLeaseForTest = searchWordCountsFillLease

var ServerAwaitCrossProjectForTest = (*server).AwaitCrossProject

func ServerBeforeCrossProjectReadForTest(v *server) *func(ctx context.Context) error {
	return &v.BeforeCrossProjectRead
}

func ServerBeforeSearchAskStatesForTest(v *server) *func(ctx context.Context) error {
	return &v.BeforeSearchAskStates
}

var ServerBeginKeywordReadForTest = (*server).BeginKeywordRead

func ServerBeginKeywordReadFuncForTest(v *server) func(ctx context.Context, parameters core.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return v.BeginKeywordRead
}

var ServerBeginMeaningReadForTest = (*server).BeginMeaningRead

func ServerBeginMeaningReadFuncForTest(v *server) func(ctx context.Context, parameters core.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return v.BeginMeaningRead
}

var ServerBeginMeaningScanForTest = (*server).BeginMeaningScan

var ServerBeginSearchScanForTest = (*server).BeginSearchScan

var ServerDecisionBlockChecksForTest = (*server).DecisionBlockChecks

var ServerDrainSearchItemsBeforeSearchForTest = (*server).DrainSearchItemsBeforeSearch

var ServerDuplicateGateForTest = (*server).DuplicateGate

var ServerEmbedQueryBoundedForTest = (*server).EmbedQueryBounded

var ServerInsertSearchRecordForTest = (*server).InsertSearchRecord

func ServerKeepLosingKeywordReadForTest(v *server) *bool { return &v.KeepLosingKeywordRead }

var ServerMeaningSearchSlotsForTest = (*server).MeaningSearchSlots

var ServerMeaningSlotWaitBoundForTest = (*server).MeaningSlotWaitBound

func ServerMeaningStatementBoundForTest(v *server) *time.Duration { return &v.MeaningStatementBound }

func ServerNearCopyRowIDForTest(v *server) *func() string { return &v.NearCopyRowID }

var ServerQueryEmbeddersForTest = (*server).QueryEmbedders

var ServerReadAfterPageForTest = (*server).ReadAfterPage

var ServerRecordRelatedChecksForTest = (*server).RecordRelatedChecks

var ServerRelatedCheckOfForTest = (*server).RelatedCheckOf

var ServerRelatedMeaningStageForTest = (*server).RelatedMeaningStage

var ServerRelatedOtherProjectsForTest = (*server).RelatedOtherProjects

func ServerRelatedRecordRetryingForTest(v *server) *atomic.Int32 { return &v.RelatedRecordRetrying }

var ServerRelatedSearchForTest = (*server).RelatedSearch

var ServerRunMeaningSearchForTest = (*server).RunMeaningSearch

var ServerRunRelatedCheckForTest = (*server).RunRelatedCheck

var ServerRunSearchForTest = (*server).RunSearch

var ServerSearchAsksAtTheCutForTest = (*server).SearchAsksAtTheCut

var ServerSearchBoundsForTest = (*server).SearchBounds

func ServerSearchCutKeywordBudgetForTest(v *server) *time.Duration { return &v.SearchCutKeywordBudget }

func ServerSearchDegradedForTest(v *server) **metrics.Counter { return &v.SearchDegraded }

var ServerSearchReadForTest = (*server).SearchRead

func ServerSearchReadSettledForTest(v *server) *atomic.Pointer[store.SearchRead] {
	return &v.SearchReadSettled
}

var ServerSearchReadsForTest = (*server).SearchReads

func ServerSearchScannedForTest(v *server) *func(displaymodel.SearchResponse) {
	return &v.SearchScanned
}

var ServerStatementBoundForTest = (*server).StatementBound

var ServerStoreSearchRecordForTest = (*server).StoreSearchRecord

var ServerWriteNearCopyCheckForTest = (*server).WriteNearCopyCheck

var SweepSearchRecordsForTest = sweepSearchRecords
