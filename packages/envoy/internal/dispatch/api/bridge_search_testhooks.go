//go:build testhooks

package api

import (
	"context"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var MisnamedAbsentForTest = misnamedAbsent

var RunSearchCountsOnForTest = runSearchCountsOn

var RunKeyFillOnForTest = runKeyFillOn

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

func ServerPickRelatedTermsForTest(
	v *server, ctx context.Context, database core.BeginnerForTest, project, text, title string,
	exclude core.RelatedExclusionForTest, viewer model.Viewer, drop bool,
) (core.RelatedTermsForTest, error) {
	tx, err := database.Begin(ctx)
	if err != nil {
		return core.RelatedTermsForTest{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return v.PickRelatedTerms(ctx, tx, project, text, title, exclude, viewer, drop)
}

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

var (
	IndexesSplittingReadersForTest = indexesSplittingReaders

	RowVisibilityAdmittedForTest = rowVisibilityAdmitted
)
