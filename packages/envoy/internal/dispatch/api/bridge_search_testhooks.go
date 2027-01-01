//go:build testhooks

package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchStepAsksAtCutForTest = searchkit.SearchStepAsksAtCutForTest

const SearchStepDisplayForTest = searchkit.SearchStepDisplayForTest

var ServerAwaitCrossProjectForTest = func(s *server, meaningCtx context.Context, cross <-chan []displaymodel.SearchResult, leg *searchkit.CrossProjectLeg) ([]displaymodel.SearchResult, *asks.CrossProject) {
	return searchkit.Of(s.Server).AwaitCrossProject(meaningCtx, cross, leg)
}

func ServerBeforeCrossProjectReadForTest(v *server) *func(ctx context.Context) error {
	return &v.Hooks.BeforeCrossProjectRead
}

func ServerBeforeSearchAskStatesForTest(v *server) *func(ctx context.Context) error {
	return &v.Hooks.BeforeSearchAskStates
}

var ServerBeginKeywordReadForTest = func(s *server, ctx context.Context, parameters searchkit.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return searchkit.Of(s.Server).BeginKeywordRead(ctx, parameters, bound)
}

func ServerBeginKeywordReadFuncForTest(v *server) func(ctx context.Context, parameters searchkit.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return searchkit.Of(v.Server).BeginKeywordRead
}

var ServerBeginMeaningReadForTest = func(s *server, ctx context.Context, parameters searchkit.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return searchkit.Of(s.Server).BeginMeaningRead(ctx, parameters, bound)
}

func ServerBeginMeaningReadFuncForTest(v *server) func(ctx context.Context, parameters searchkit.SearchParameters, bound time.Duration) (pgx.Tx, error) {
	return searchkit.Of(v.Server).BeginMeaningRead
}

var ServerBeginMeaningScanForTest = func(s *server, ctx context.Context) (pgx.Tx, error) {
	return searchkit.Of(s.Server).BeginMeaningScan(ctx)
}

var ServerBeginSearchScanForTest = func(s *server, ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	return searchkit.Of(s.Server).BeginSearchScan(ctx, scan, bound)
}

var ServerDecisionBlockChecksForTest = func(s *server, ctx context.Context, artifact model.Artifact, blocks []docs.AddedAskBlock, actor model.Actor, committed time.Time, viewer func(context.Context) (model.Viewer, error)) []displaymodel.DecisionBlockCheck {
	return documents.Of(s.Server).DecisionBlockChecks(ctx, artifact, blocks, actor, committed, viewer)
}

var ServerDrainSearchItemsBeforeSearchForTest = func(s *server, ctx context.Context) error {
	return searchkit.Of(s.Server).DrainSearchItemsBeforeSearch(ctx)
}

func ServerKeepLosingKeywordReadForTest(v *server) *bool { return &v.Hooks.KeepLosingKeywordRead }

func ServerQueryEmbeddingEndedForTest(v *server) *func() { return &v.Hooks.QueryEmbeddingEnded }

var ServerMeaningSearchSlotsForTest = func(s *server) core.MeaningSlots { return searchkit.Of(s.Server).MeaningSearchSlots() }

var ServerMeaningSlotWaitBoundForTest = func(s *server) time.Duration { return searchkit.Of(s.Server).MeaningSlotWaitBound() }

func ServerNearCopyRowIDForTest(v *server) *func() string { return &v.NearCopyRowID }

var ServerPickRelatedTermsForTest = func(s *server, ctx context.Context, q core.RelatedTermReader, project string, text string, title string, exclude searchkit.RelatedExclusion, viewer model.Viewer, drop bool) (searchkit.RelatedTerms, error) {
	return searchkit.Of(s.Server).PickRelatedTerms(ctx, q, project, text, title, exclude, viewer, drop)
}

var ServerRelatedCheckOfForTest = func(s *server, r *http.Request, input searchkit.RelatedInput) (*displaymodel.Suggestions, *int) {
	return searchkit.Of(s.Server).RelatedCheckOf(r, input)
}

var ServerRelatedMeaningStageForTest = func(s *server, ctx context.Context, crossRead context.Context, project string, text string, embedding *searchkit.RelatedEmbedding, viewer model.Viewer, pick *searchkit.RelatedPick, excluded []string, trees bool) searchkit.RelatedStage {
	return searchkit.Of(s.Server).RelatedMeaningStage(ctx, crossRead, project, text, embedding, viewer, pick, excluded, trees)
}

var ServerRelatedOtherProjectsForTest = func(s *server, ctx context.Context, vector []float32, project string, identity string, viewer model.Viewer, leg *searchkit.CrossProjectLeg) ([]displaymodel.SearchResult, error) {
	return searchkit.Of(s.Server).RelatedOtherProjects(ctx, vector, project, identity, viewer, leg)
}

func ServerRelatedRecordRetryingForTest(v *server) *atomic.Int32 { return &v.RelatedRecordRetrying }

var ServerRelatedSearchForTest = func(s *server, ctx context.Context, tx pgx.Tx, statement searchkit.RelatedStatement, project string, viewer model.Viewer, picked searchkit.RelatedTerms, matches searchkit.RelatedMatches, excluded []string, trees bool, vectors []any, meaning ...any) (displaymodel.SearchResponse, error) {
	return searchkit.Of(s.Server).RelatedSearch(ctx, tx, statement, project, viewer, picked, matches, excluded, trees, vectors, meaning...)
}

var ServerRunMeaningSearchForTest = func(s *server, ctx context.Context, parameters searchkit.SearchParameters, embedding *searchkit.QueryEmbedding) (searchkit.SearchPageForTest, error) {
	return searchkit.Of(s.Server).RunMeaningSearch(ctx, parameters, embedding)
}

var ServerRunRelatedCheckForTest = func(s *server, ctx context.Context, input searchkit.RelatedInput, started time.Time) (*displaymodel.Suggestions, searchkit.RelatedRecord) {
	return searchkit.Of(s.Server).RunRelatedCheck(ctx, input, started)
}

var ServerRunSearchForTest = func(s *server, ctx context.Context, origin searchorigin.Origin, parameters searchkit.SearchParameters) (displaymodel.SearchResponse, error) {
	return searchkit.Of(s.Server).RunSearch(ctx, origin, parameters)
}

var ServerSearchBoundsForTest = func(s *server, ctx context.Context) (time.Duration, time.Duration) {
	return searchkit.Of(s.Server).SearchBounds(ctx)
}

func ServerSearchBesideWaitForTest(v *server) *time.Duration { return &v.SearchBesideWait }

func ServerSearchCutKeywordBudgetForTest(v *server) *time.Duration { return &v.SearchCutKeywordBudget }

func ServerSearchScannedForTest(v *server) *func(displaymodel.SearchResponse) {
	return &v.Hooks.SearchScanned
}

var ServerStatementBoundForTest = func(s *server) time.Duration { return searchkit.Of(s.Server).StatementBound() }

var ServerStoreSearchRecordForTest = func(s *server, ctx context.Context, trace *searchkit.SearchTrace) {
	searchkit.Of(s.Server).StoreSearchRecord(ctx, trace)
}

var ServerWriteNearCopyCheckForTest = func(s *server, ctx context.Context, q core.Queryer, row graphkit.NearCopyCheckRow, check *graphkit.NearCopyCheck) error {
	return graphkit.Of(s.Server).WriteNearCopyCheck(ctx, q, row, check)
}
