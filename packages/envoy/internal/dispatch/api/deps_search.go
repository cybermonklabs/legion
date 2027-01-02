package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

func newSearchDeps(input SearchDepsInput) core.SearchDeps {
	return core.SearchDeps{
		HedgeEmbedder:           input.HedgeEmbedder,
		EmbedKeepWarmInterval:   input.EmbedKeepWarmInterval,
		EmbedKeepWarmIdentity:   input.EmbedKeepWarmIdentity,
		MeaningVectorArms:       input.MeaningVectorArms,
		MeaningSlots:            input.MeaningSlots,
		SearchHedgeAfter:        input.SearchHedgeAfter,
		SearchAddedIssues:       input.SearchAddedIssues,
		SearchOneKeywordList:    input.SearchOneKeywordList,
		SearchOneListRestricted: input.SearchOneListRestricted,
		SearchConditionStops:    input.SearchConditionStops,
		SearchCountedBatch:      input.SearchCountedBatch,
		SearchListedTitles:      input.SearchListedTitles,
		SearchItemsWorkerRuns:   input.SearchItemsWorkerRuns,
	}
}

type SearchDepsInput struct {
	// Embedder embeds a search request's query for meaning search; nil turns it off.
	Embedder embed.Embedder
	// HedgeEmbedder is where a query embedding's second call goes; nil sends it to Embedder. See
	// Deps.HedgeEmbedder.
	HedgeEmbedder embed.Embedder
	// EmbedKeepWarmInterval and EmbedKeepWarmIdentity are the keep-warm's interval
	// (DISPATCH_EMBED_KEEP_WARM_INTERVAL) and the identity of the deployment it calls, both zero
	// where it does not run. See Deps.EmbedKeepWarmInterval.
	EmbedKeepWarmInterval time.Duration
	EmbedKeepWarmIdentity string
	MeaningVectorArms     core.MeaningVectorArms
	MeaningSlots          int
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER. See Deps.SearchHedgeAfter.
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// SearchOneKeywordList is DISPATCH_SEARCH_KEYWORD_LIST=one. See Deps.SearchOneKeywordList.
	SearchOneKeywordList bool
	// SearchOneListRestricted is DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=one. See
	// Deps.SearchOneListRestricted.
	SearchOneListRestricted bool
	SearchConditionStops    bool
	// SearchCountedBatch is DISPATCH_SEARCH_KEYWORD_BATCH=counted. See
	// Deps.SearchCountedBatch.
	SearchCountedBatch bool
	// SearchListedTitles is DISPATCH_SEARCH_KEYWORD_TITLES=listed. See Deps.SearchListedTitles.
	SearchListedTitles bool
	// SearchItemsWorkerRuns says a worker process of the same database runs RunSearchItemsWorker. See Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
}
