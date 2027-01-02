//go:build testhooks

package testserver

import (
	"cmp"
	"slices"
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
	return search.SearchDepsInput{Embedder: options.Embedder, HedgeEmbedder: options.HedgeEmbedder, MeaningVectorArms: options.MeaningVectorArms, MeaningSlots: options.MeaningSlots, SearchReranking: options.Reranking, SearchAddedIssues: options.SearchAddedIssues, SearchOneKeywordList: options.SearchOneKeywordList, SearchOneListRestricted: options.SearchOneListRestricted, SearchLiveMean: options.SearchLiveMean, SearchConditionStops: true}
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

// WithMeaningVectorArms runs a test on a server that finds issues and asks in meaning_vectors, as every
// server does, and on one that finds every kind there, each on a database whose fill of meaning_vectors has
// run to its end.
func WithMeaningVectorArms(t *testing.T, run func(*testing.T, TestServerOptions), open ...func(*testing.T) *store.Store) {
	t.Helper()
	for _, arms := range []core.MeaningVectorArms{core.MeaningVectorArmsOn, core.MeaningVectorArmsAll} {
		name, all := "arms on", arms == core.MeaningVectorArmsAll
		if all {
			name = "all arms on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var database *store.Store
			if len(open) != 0 {
				database = open[0](t)
			} else {
				database = storetest.Open(t)
			}
			options := TestServerOptions{Store: database}
			options.MeaningVectorArms = arms
			apitest.FillMeaningVectors(t, t.Context(), options.Store)
			run(t, options)
			servers := QuietServersOn(options.Store.Pool.Config().ConnConfig.Database)
			if len(servers) == 0 {
				t.Fatal("the fixture registered no server on its database")
			}
			for _, registered := range servers {
				AwaitBackgroundWrites(t, registered.Served)
				if got := searchkit.ServerMeaningVectorsFillOnForTest(registered.Served.Server, t.Context(), options.Store.Pool); got != core.FillDone {
					t.Errorf("the server reads the meaning vector fill as %d, want %d", got, core.FillDone)
				}
			}
			records := SearchRecordsWhere(t, options.Store, "true")
			if len(records) == 0 {
				t.Fatal("the fixture made no search record")
			}
			for _, record := range records {
				if record.KeywordsOnly {
					continue
				}
				want := record.Filters.AsOf == "" && (all || searchesAnIssueOrAnAsk(record.Filters.Kinds))
				if vectors := strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest); vectors != want {
					t.Errorf("search %s for %q as of %q of the kinds %v recorded shape %q, want vector arms running: %t", record.ID, record.Words, record.Filters.AsOf, record.Filters.Kinds, record.Shape, want)
				}
			}
		})
	}
}

func searchesAnIssueOrAnAsk(kinds []string) bool {
	return len(kinds) == 0 || slices.Contains(kinds, "issue") || slices.Contains(kinds, "ask")
}
