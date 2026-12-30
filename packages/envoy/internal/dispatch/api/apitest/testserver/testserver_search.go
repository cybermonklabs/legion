//go:build testhooks

package testserver

import (
	"cmp"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func searchTestInput(options apitest.SearchTestOptions) api.SearchDepsInput {
	return api.SearchDepsInput{Embedder: options.Embedder, HedgeEmbedder: options.HedgeEmbedder, SearchHedgeAfter: options.SearchHedgeAfter, SearchAddedIssues: options.SearchAddedIssues}
}

func searchTestDeps(options apitest.SearchTestOptions, deps *core.Deps) {
	deps.SearchItemsWorkerRuns = options.SearchItemsWorkerRuns
}

func searchTestServed(options apitest.SearchTestOptions, served *api.ServerForTest) {
	(*api.ServerCutStatementBoundForTest(served)) = options.CutStatementBound
	(*api.ServerSearchBesideWaitForTest(served)) = apitest.OnOneConnection
	if options.ReadsBeside {
		(*api.ServerSearchBesideWaitForTest(served)) = apitest.PastTheRun
	}
	(*api.ServerSlotWaitForTest(served)) = options.SlotWait
	(*api.ServerEmbedBudgetForTest(served)) = cmp.Or(options.EmbedBudget, apitest.PastTheRun)
	(*api.ServerWriteSearchBudgetForTest(served)) = cmp.Or(options.WriteSearchBudget, apitest.PastTheRun)
}

func searchTestRelatedBound(options apitest.SearchTestOptions, served *api.ServerForTest) {
	withRelatedBound(served, options.RelatedBound)
}
