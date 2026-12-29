//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func searchTestInput(options apitest.SearchTestOptions) api.SearchDepsInput {
	return api.SearchDepsInput{Embedder: options.Embedder, SearchHedgeAfter: options.SearchHedgeAfter, SearchAddedIssues: options.SearchAddedIssues}
}

func searchTestDeps(options apitest.SearchTestOptions, deps *core.Deps) {
	deps.SearchItemsWorkerRuns = options.SearchItemsWorkerRuns
}

func searchTestServed(options apitest.SearchTestOptions, served *api.ServerForTest) {
	(*api.ServerCutStatementBoundForTest(served)) = options.CutStatementBound
	(*api.ServerSlotWaitForTest(served)) = options.SlotWait
}

func searchTestRelatedBound(options apitest.SearchTestOptions, served *api.ServerForTest) {
	withRelatedBound(served, options.RelatedBound)
}
