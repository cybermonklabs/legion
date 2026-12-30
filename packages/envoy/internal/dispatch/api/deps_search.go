package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

type searchDeps struct {
	// HedgeEmbedder is where a query embedding's second call goes (queryEmbedders): another
	// deployment of Embedder's model and version on Embedder's endpoint and credential
	// (cmd/dispatch: DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT), whose answer is compared as Embedder's.
	// The embedding queue never calls it. Nil, which every deployment that has not set it runs,
	// sends the second call to Embedder.
	HedgeEmbedder embed.Embedder
	// EmbedKeepWarmInterval and EmbedKeepWarmIdentity are the embedder's keep-warm's interval and
	// the identity of the one deployment it calls (cmd/dispatch: DISPATCH_EMBED_KEEP_WARM_INTERVAL
	// and DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT), both zero, the default, where it does not run. The
	// command runs the keep-warm (embed.KeepWarm), not the API: search reads neither, but the
	// keep-warm changes how long its query embeddings take, so its pipeline version names both
	// (searchPipelineInputs).
	EmbedKeepWarmInterval time.Duration
	EmbedKeepWarmIdentity string
	// MeaningVectors is which meaning_vectors partitions this process has read into the database's
	// shared buffers (cmd/dispatch runs RunMeaningVectorPrewarm on it). A search of the present reads
	// a small project's copies exactly and walks the graph of a large project's warm partition for
	// its document and comment arms (meaningVectorReachIn), where MeaningVectorArms is on or the
	// search asks for the arms; nil, as every server a test builds leaves it unless it says
	// otherwise, runs neither arm, and documents and comments are ranked by their keyword arms and
	// the meaning of their own windows.
	MeaningVectors *MeaningVectorResidency
	// MeaningVectorArms runs the meaning arms of every search and related-item check over
	// meaning_vectors once its fill is done (cmd/dispatch: DISPATCH_MEANING_VECTOR_ARMS). Off, only
	// a search of the present whose request asks for them runs them.
	MeaningVectorArms bool
	// SearchHedgeAfter is how long a search of the present lets its meaning statement run alone
	// before it starts its keyword statement beside it, on a second connection, under what is left
	// of searchStatementBound (cmd/dispatch: DISPATCH_SEARCH_HEDGE_AFTER; runHedgedMeaningSearch).
	// Zero, which every deployment that has not set it runs, is no hedge: a meaning statement that
	// runs out is followed by one keyword read of searchTimeoutFallbackBudget, the fallback after
	// the bound. A search at a cut keeps its own split whatever it is (searchBoundsAtACut).
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// SearchItemsWorkerRuns says a worker process runs the search items worker (cmd/dispatch,
	// RunSearchItemsWorker, woken by each commit that queued a row), this process or another of
	// the same database, so a write reaches search_items within about a second of its commit.
	// Where it is false, as for every server a test builds, a search of the present drains
	// search_items_queue before it reads (drainSearchItemsBeforeSearch), so it reads every write
	// committed before it.
	SearchItemsWorkerRuns bool
}

func newSearchDeps(input SearchDepsInput) searchDeps {
	return searchDeps{
		HedgeEmbedder:         input.HedgeEmbedder,
		EmbedKeepWarmInterval: input.EmbedKeepWarmInterval,
		EmbedKeepWarmIdentity: input.EmbedKeepWarmIdentity,
		MeaningVectors:        input.MeaningVectors,
		MeaningVectorArms:     input.MeaningVectorArms,
		SearchHedgeAfter:      input.SearchHedgeAfter,
		SearchAddedIssues:     input.SearchAddedIssues,
		SearchItemsWorkerRuns: input.SearchItemsWorkerRuns,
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
	// MeaningVectors is the process's meaning vector residency. See Deps.MeaningVectors.
	MeaningVectors *MeaningVectorResidency
	// MeaningVectorArms is DISPATCH_MEANING_VECTOR_ARMS. See Deps.MeaningVectorArms.
	MeaningVectorArms bool
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER. See Deps.SearchHedgeAfter.
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// SearchItemsWorkerRuns says a worker process of the same database runs RunSearchItemsWorker. See Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
}
