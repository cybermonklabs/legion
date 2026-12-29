package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

func newSearchDeps(input SearchDepsInput) core.SearchDeps {
	return core.SearchDeps{
		SearchHedgeAfter:      input.SearchHedgeAfter,
		SearchAddedIssues:     input.SearchAddedIssues,
		SearchItemsWorkerRuns: input.SearchItemsWorkerRuns,
	}
}

type SearchDepsInput struct {
	// Embedder embeds a search request's query for meaning search; nil turns it off.
	Embedder embed.Embedder
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER. See Deps.SearchHedgeAfter.
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// SearchItemsWorkerRuns says a worker process of the same database runs RunSearchItemsWorker. See Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
}
