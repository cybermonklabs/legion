//go:build testhooks

package testserver

import (
	"cmp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func searchTestInput(options apitest.SearchTestOptions) api.SearchDepsInput {
	return api.SearchDepsInput{Embedder: options.Embedder, HedgeEmbedder: options.HedgeEmbedder, MeaningVectorArms: options.MeaningVectorArms, MeaningSlots: options.MeaningSlots, SearchHedgeAfter: options.SearchHedgeAfter, SearchAddedIssues: options.SearchAddedIssues, SearchOneKeywordList: options.SearchOneKeywordList, SearchOneListRestricted: options.SearchOneListRestricted, SearchConditionStops: true, SearchCountedBatch: options.SearchCountedBatch, SearchListedTitles: options.SearchListedTitles}
}

func searchTestDeps(options apitest.SearchTestOptions, deps *core.Deps) {
	deps.SearchItemsWorkerRuns = options.SearchItemsWorkerRuns
}

func searchTestServed(options apitest.SearchTestOptions, served *api.ServerForTest) {
	(*api.ServerCutStatementBoundForTest(served)) = options.CutStatementBound
	(*api.ServerSlotWaitForTest(served)) = options.SlotWait
	(*api.ServerEmbedBudgetForTest(served)) = cmp.Or(options.EmbedBudget, apitest.PastTheRun)
	(*api.ServerWriteSearchBudgetForTest(served)) = cmp.Or(options.WriteSearchBudget, apitest.PastTheRun)
	served.KeywordListWideRows = options.KeywordListWideRows
	served.MeaningVectorExactWindows = options.MeaningVectorExactWindows
	served.MeaningWalkSettings = options.MeaningWalkSettings
	served.MeaningGraphTuning = options.MeaningGraphTuning
	served.MeaningColdBudget = options.MeaningColdBudget
	served.MeaningQueueHelpers = options.MeaningQueueHelpers
	served.ForceMeaningVectorWalk = options.ForceMeaningVectorWalk
}

func searchTestRelatedBound(options apitest.SearchTestOptions, served *api.ServerForTest) {
	withRelatedBound(served, options.RelatedBound)
}

// WithMeaningVectorArms runs a test on a server that finds no kind in meaning_vectors, and on one that
// finds every kind there.
func WithMeaningVectorArms(t *testing.T, run func(*testing.T, TestServerOptions), open ...func(*testing.T) *store.Store) {
	t.Helper()
	for _, arms := range []core.MeaningVectorArms{core.MeaningVectorArmsOff, core.MeaningVectorArmsAll} {
		name, on := "arms off", arms != core.MeaningVectorArmsOff
		if on {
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
			if on {
				apitest.SeedExec(t, options.Store, "an unfinished meaning vector fill", `update meaning_vectors_fill set done = false`)
				apitest.FillMeaningVectors(t, t.Context(), options.Store)
			}
			run(t, options)
			servers := QuietServersOn(options.Store.Pool.Config().ConnConfig.Database)
			if len(servers) == 0 {
				t.Fatal("the fixture registered no server on its database")
			}
			for _, registered := range servers {
				AwaitBackgroundWrites(t, registered.served)
				want := core.FillNotDoneForTest
				if on {
					want = core.FillDoneForTest
				}
				if got := core.ServerMeaningVectorArmsFillForTest(registered.served.Server, t.Context(), options.Store.Pool, core.MeaningVectorArmsOff); got != want {
					t.Errorf("the server selects meaning vector fill state %d, want %d with arms on: %t", got, want, on)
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
				if vectors := strings.HasSuffix(record.Shape, core.SearchShapeVectorsForTest); vectors != on {
					t.Errorf("search %s for %q recorded shape %q, want vector arms running: %t", record.ID, record.Words, record.Shape, on)
				}
			}
		})
	}
}
