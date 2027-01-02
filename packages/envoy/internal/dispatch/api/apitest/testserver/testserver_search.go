//go:build testhooks

package testserver

import (
	"cmp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func searchTestInput(options apitest.SearchTestOptions) search.SearchDepsInput {
	return search.SearchDepsInput{Embedder: options.Embedder, HedgeEmbedder: options.HedgeEmbedder, MeaningSlots: options.MeaningSlots, SearchReranking: options.Reranking, SearchAddedIssues: options.SearchAddedIssues, SearchOneKeywordList: options.SearchOneKeywordList, SearchOneListRestricted: options.SearchOneListRestricted, SearchLiveMean: options.SearchLiveMean}
}

func searchTestDeps(options apitest.SearchTestOptions, deps *core.Deps) {
	deps.SearchItemsWorkerRuns = options.SearchItemsWorkerRuns
}

func searchTestServed(options apitest.SearchTestOptions, served *api.ServerForTest) {
	(*api.ServerCutStatementBoundForTest(served)) = options.CutStatementBound
	(*api.ServerSearchBesideWaitForTest(served)) = apitest.OnOneConnection
	(*api.ServerSlotWaitForTest(served)) = options.SlotWait
	(*api.ServerEmbedBudgetForTest(served)) = cmp.Or(options.EmbedBudget, apitest.PastTheRun)
	(*api.ServerWriteSearchBudgetForTest(served)) = cmp.Or(options.WriteSearchBudget, apitest.PastTheRun)
	served.KeywordListWideRows = options.KeywordListWideRows
	served.Hooks.MeaningVectorExactWindows = options.MeaningVectorExactWindows
	served.Hooks.MeaningWalkSettings = options.MeaningWalkSettings
	served.Hooks.MeaningGraphTuning = options.MeaningGraphTuning
	served.MeaningColdBudget = options.MeaningColdBudget
	served.Hooks.MeaningQueueHelpers = options.MeaningQueueHelpers
	served.Hooks.ForceMeaningVectorWalk = options.ForceMeaningVectorWalk
}

func searchTestRelatedBound(options apitest.SearchTestOptions, served *api.ServerForTest) {
	withRelatedBound(served, options.RelatedBound)
}

// WithMeaningSearches runs run on a database whose fill of meaning_vectors has run to its end, and fails where a
// server of it then counts that fill as unfinished or a search of the present by meaning ran without its meaning queue.
func WithMeaningSearches(t *testing.T, run func(*testing.T, TestServerOptions), open ...func(*testing.T) *store.Store) {
	t.Helper()
	var database *store.Store
	if len(open) != 0 {
		database = open[0](t)
	} else {
		database = storetest.Open(t)
	}
	apitest.FillMeaningVectors(t, t.Context(), database)
	run(t, TestServerOptions{Store: database})
	servers := QuietServersOn(database.Pool.Config().ConnConfig.Database)
	if len(servers) == 0 {
		t.Fatal("the fixture registered no server on its database")
	}
	for _, registered := range servers {
		AwaitBackgroundWrites(t, registered.Served)
		if got := searchkit.ServerMeaningVectorsFillOnForTest(registered.Served.Server, t.Context(), database.Pool); got != core.FillDone {
			t.Errorf("the server reads the meaning vector fill as %d, want %d", got, core.FillDone)
		}
	}
	records := SearchRecordsWhere(t, database, "true")
	if len(records) == 0 {
		t.Fatal("the fixture made no search record")
	}
	for _, record := range records {
		if record.KeywordsOnly {
			continue
		}
		want := record.Filters.AsOf == ""
		if vectors := strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest); vectors != want {
			t.Errorf("search %s for %q as of %q recorded shape %q, want its meaning queue run: %t", record.ID, record.Words, record.Filters.AsOf, record.Shape, want)
		}
	}
}
