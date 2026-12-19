package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// searchDeps holds the search module's part of Deps.
type searchDeps struct {
	// Embedder embeds a search request's query for meaning search (LEGION-549), and its Identity
	// is the only one search compares queries with (INFRA-393); nil means Dispatch has no
	// embedder, and search answers keyword-only on every request, always setting
	// SearchResponse.Degraded.
	Embedder embed.Embedder
	// SearchHedgeAfter is how long a search of the present lets its meaning statement run alone
	// before it starts its keyword statement beside it, on a second connection, under what is left
	// of searchStatementBound (cmd/dispatch: DISPATCH_SEARCH_HEDGE_AFTER; runHedgedMeaningSearch).
	// Zero, which every deployment that has not set it runs, is no hedge: a meaning statement that
	// runs out is followed by one keyword read of searchTimeoutFallbackBudget, the fallback after
	// the bound. A search at a cut keeps its own split whatever it is (searchBoundsAtACut).
	SearchHedgeAfter time.Duration
	// SearchItemsWorkerRuns says this server's process runs the search items worker (cmd/dispatch,
	// RunSearchItemsWorker, every second), so a write reaches search_items within about a second of
	// its commit. Where it is false, as for every server a test builds, a search of the present
	// drains search_items_queue before it reads (drainSearchItemsBeforeSearch), so it reads every
	// write committed before it.
	SearchItemsWorkerRuns bool
}

// SearchDepsInput holds the search module's part of DepsInput.
type SearchDepsInput struct {
	// Embedder embeds a search request's query for meaning search (LEGION-549); nil turns it off.
	Embedder embed.Embedder
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER. See Deps.SearchHedgeAfter.
	SearchHedgeAfter time.Duration
	// SearchItemsWorkerRuns says the process runs RunSearchItemsWorker. See Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
}

func newSearchDeps(input SearchDepsInput) searchDeps {
	return searchDeps{
		Embedder:              input.Embedder,
		SearchHedgeAfter:      input.SearchHedgeAfter,
		SearchItemsWorkerRuns: input.SearchItemsWorkerRuns,
	}
}
