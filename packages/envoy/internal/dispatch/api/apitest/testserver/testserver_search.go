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
	return search.SearchDepsInput{Embedder: options.Embedder, HedgeEmbedder: options.HedgeEmbedder, MeaningVectorArms: options.MeaningVectorArms, MeaningSlots: options.MeaningSlots, SearchReranking: options.Reranking, SearchAddedIssues: options.SearchAddedIssues, SearchOneKeywordList: options.SearchOneKeywordList, SearchOneListRestricted: options.SearchOneListRestricted, SearchLiveMean: options.SearchLiveMean}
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

// WithMeaningVectorArms runs run in two parallel subtests, "arms off" and "arms on", each on a
// database of its own (WithMeaningVectorArm).
func WithMeaningVectorArms(t *testing.T, run func(*testing.T, TestServerOptions), open ...func(*testing.T) *store.Store) {
	t.Helper()
	for _, arms := range []bool{false, true} {
		name := "arms off"
		if arms {
			name = "arms on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			WithMeaningVectorArm(t, arms, true, run, open...)
		})
	}
}

// WithMeaningVectorArm runs run with the meaning vector arms on or off, on the database open gives
// (storetest.Open without it), and then holds each server on that database to the arms' fill
// state and each search record's shape to a read of the arms. Where run searches, it also holds
// that run made a search record; a run that sends no search may make none.
func WithMeaningVectorArm(t *testing.T, arms, searches bool, run func(*testing.T, TestServerOptions), open ...func(*testing.T) *store.Store) {
	t.Helper()
	var database *store.Store
	if len(open) != 0 {
		database = open[0](t)
	} else {
		database = storetest.Open(t)
	}
	options := TestServerOptions{Store: database}
	options.MeaningVectorArms = arms
	if arms {
		apitest.SeedExec(t, options.Store, "an unfinished meaning vector fill", `update meaning_vectors_fill set done = false`)
		apitest.FillMeaningVectors(t, t.Context(), options.Store)
	}
	run(t, options)
	servers := QuietServersOn(options.Store.Pool.Config().ConnConfig.Database)
	if len(servers) == 0 {
		t.Fatal("the fixture registered no server on its database")
	}
	for _, registered := range servers {
		AwaitBackgroundWrites(t, registered.Served)
		want := core.FillNotDone
		if arms {
			want = core.FillDone
		}
		if got := searchkit.ServerMeaningVectorArmsFillForTest(registered.Served.Server, t.Context(), options.Store.Pool, false); got != want {
			t.Errorf("the server selects meaning vector fill state %d, want %d with arms on: %t", got, want, arms)
		}
	}
	records := SearchRecordsWhere(t, options.Store, "true")
	if searches && len(records) == 0 {
		t.Fatal("the fixture made no search record")
	}
	for _, record := range records {
		if record.KeywordsOnly {
			continue
		}
		want := arms && record.Filters.AsOf == ""
		if vectors := strings.HasSuffix(record.Shape, searchkit.SearchShapeVectorsForTest); vectors != want {
			t.Errorf("search %s for %q as of %q recorded shape %q, want vector arms running: %t", record.ID, record.Words, record.Filters.AsOf, record.Shape, want)
		}
	}
}
