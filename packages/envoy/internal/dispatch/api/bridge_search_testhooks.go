//go:build testhooks

package api

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchIndexCompactionIntervalForTest = searchIndexCompactionInterval

const SearchIndexGiveBackCallsForTest = searchIndexGiveBackCalls

const SearchIndexGiveBackLongLineForTest = searchIndexGiveBackLongLine

const SearchIndexGiveBackSyncLineForTest = searchIndexGiveBackSyncLine

const SearchIndexCompactionPauseForTest = searchIndexCompactionPause

const SearchIndexCompactionPausedLineForTest = searchIndexCompactionPausedLine

const SearchIndexCompactionReadLineForTest = searchIndexCompactionReadLine

const SearchIndexStepEndedLineForTest = searchIndexStepEndedLine

const SearchIndexStepGaveWayLineForTest = searchIndexStepGaveWayLine

const SearchIndexStepLookLineForTest = searchIndexStepLookLine

const SearchIndexStepBusyLineForTest = searchIndexStepBusyLine

const SearchIndexStepCutLineForTest = searchIndexStepCutLine

const SearchIndexStepFailedLineForTest = searchIndexStepFailedLine

const SearchIndexStepLineForTest = searchIndexStepLine

const SearchIndexVacuumLongForTest = searchIndexVacuumLong

const SearchIndexVacuumLongLineForTest = searchIndexVacuumLongLine

func NewSearchIndexCompactionForTest(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return newSearchIndexCompaction(c, compactor, SearchIndexUpkeep{OneList: true})
}

func NewSearchIndexCompactionInStepsForTest(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return newSearchIndexCompaction(c, compactor, SearchIndexUpkeep{OneList: true, JoinsInSteps: true})
}

func NewSearchIndexCompactionApartForTest(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return newSearchIndexCompaction(c, compactor, SearchIndexUpkeep{OneList: true, JoinsInSteps: true, StepsApart: true})
}

var NewSearchIndexWriteOutForTest = newSearchIndexWriteOut

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

var RunSearchIndexWriteOutOnForTest = runSearchIndexWriteOutOn

var SearchIndexCompactionRunForTest = (*searchIndexCompaction).run

var SearchIndexWriteOutRunForTest = (*searchIndexWriteOut).run

const (
	SearchPagesWarmLineForTest        = searchPagesWarmLine
	SearchPagesWarmFailedLineForTest  = searchPagesWarmFailedLine
	SearchPagesWarmGivenUpLineForTest = searchPagesWarmGivenUpLine
)

var (
	LoadSearchPagesForTest      = loadSearchPages
	SearchPagesWarmLimitForTest = searchPagesWarmLimit
)

func WarmSearchPagesForTest(ctx context.Context, c clock.Clock, database *store.Store, started time.Time) (done bool, blocks int64, err error) {
	return (&searchPagesWarmer{logger: slog.Default()}).pass(ctx, c, database, started)
}

// SearchPagesWarmerForTest is one process's turn at the pass over the search pages, as its loop takes one each minute.
func SearchPagesWarmerForTest(logger *slog.Logger) func(context.Context, clock.Clock, *store.Store) int64 {
	return (&searchPagesWarmer{logger: logger}).turn
}

var DrainSearchItemsQueueForTest = drainSearchItemsQueue

const MeaningVectorIndexBuildDeferredLineForTest = meaningVectorIndexBuildDeferredLine

const MeaningVectorIndexBuildHeldLineForTest = meaningVectorIndexBuildHeldLine

var FillPacingPauseForTest = FillPacing.pause

var MisnamedAbsentForTest = misnamedAbsent

var ParseSearchKindsForTest = parseSearchKinds

const RelatedExcludeLimitForTest = relatedExcludeLimit

var RunMeaningVectorIndexBuildOnForTest = runMeaningVectorIndexBuildOn

var RunMeaningVectorIndexPassForTest = runMeaningVectorIndexPass

var RunMeaningVectorsFillOnForTest = runMeaningVectorsFillOn

var RunSearchCountsOnForTest = runSearchCountsOn

var RunKeyFillOnForTest = runKeyFillOn

var RunSearchIndexBuildOnForTest = runSearchIndexBuildOn

const SearchIndexBuildDeferredLineForTest = searchIndexBuildDeferredLine

const SearchIndexBuildFailedLineForTest = searchIndexBuildFailedLine

const SearchIndexReadyFailedLineForTest = searchIndexReadyFailedLine

const SearchIndexesBuiltLineForTest = searchIndexesBuiltLine

const SearchAuthorMaxForTest = searchAuthorMax

type SearchFiltersV2ForTest = searchFiltersV2

const SearchItemsDrainFailedForTest = searchItemsDrainFailed

const SearchItemsDrainedForTest = searchItemsDrained

var SearchItemsWorkerForTest = searchItemsWorker

const SearchItemsWorkerRetryForTest = searchItemsWorkerRetry

const SearchMaxLimitForTest = searchMaxLimit

type SearchOpenedHitForTest = searchOpenedHit

type SearchPipelineInputsForTest = searchPipelineInputs

var SearchPipelineVersionForTest = searchPipelineVersion

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

const SearchStepAsksAtCutForTest = core.SearchStepAsksAtCutForTest

const SearchStepDisplayForTest = core.SearchStepDisplayForTest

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

func ServerKeepLosingKeywordReadForTest(v *server) *bool { return &v.KeepLosingKeywordRead }

var ServerMeaningSearchSlotsForTest = (*server).MeaningSearchSlots

var ServerMeaningSlotWaitBoundForTest = (*server).MeaningSlotWaitBound

func ServerNearCopyRowIDForTest(v *server) *func() string { return &v.NearCopyRowID }

var ServerPickRelatedTermsForTest = (*server).PickRelatedTerms

var ServerRelatedCheckOfForTest = (*server).RelatedCheckOf

var ServerRelatedMeaningStageForTest = (*server).RelatedMeaningStage

var ServerRelatedOtherProjectsForTest = (*server).RelatedOtherProjects

func ServerRelatedRecordRetryingForTest(v *server) *atomic.Int32 { return &v.RelatedRecordRetrying }

var ServerRelatedSearchForTest = (*server).RelatedSearch

var ServerRunMeaningSearchForTest = (*server).RunMeaningSearch

var ServerRunRelatedCheckForTest = (*server).RunRelatedCheck

var ServerRunSearchForTest = (*server).RunSearch

var ServerSearchBoundsForTest = (*server).SearchBounds

func ServerSearchCutKeywordBudgetForTest(v *server) *time.Duration { return &v.SearchCutKeywordBudget }

func ServerSearchScannedForTest(v *server) *func(displaymodel.SearchResponse) {
	return &v.SearchScanned
}

var ServerStatementBoundForTest = (*server).StatementBound

var ServerStoreSearchRecordForTest = (*server).StoreSearchRecord

var ServerWriteNearCopyCheckForTest = (*server).WriteNearCopyCheck

var SweepSearchRecordsForTest = sweepSearchRecords

const (
	SearchDegradedMetricForTest     = searchDegradedMetric
	SearchPipelineVersionHexForTest = searchPipelineVersionHex
)

type SearchRecordReadForTest = searchRecordRead

type SearchTermStatsSkipForTest = searchTermStatsSkip

var (
	IndexesSplittingReadersForTest     = indexesSplittingReaders
	RefreshEverySearchTermStatsForTest = refreshEverySearchTermStats
	RegisterSearchDegradedForTest      = registerSearchDegraded
	RowVisibilityAdmittedForTest       = rowVisibilityAdmitted
	SearchPipelineInputsOfForTest      = searchPipelineInputsOf
)
