package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// MeaningVectorArms says which kinds of items a search of the present finds by meaning in
// meaning_vectors. Each value finds the kinds of the value before it too.
type MeaningVectorArms int

const (
	// MeaningVectorArmsOff finds no kind there: issues, asks and messages come from the graphs of embeddings.
	MeaningVectorArmsOff MeaningVectorArms = iota
	// MeaningVectorArmsOn finds issues and asks. Messages come from the graph of embeddings.
	MeaningVectorArmsOn
	// MeaningVectorArmsAll finds messages, documents and comments too. No setting of a server gives it.
	MeaningVectorArmsAll
)

type SearchDeps struct {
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
	MeaningVectorArms     MeaningVectorArms
	MeaningSlots          int
	// SearchHedgeAfter is how long a search of the present lets its meaning statement run alone
	// before it starts its keyword statement beside it, on a second connection, under what is left
	// of searchStatementBound (cmd/dispatch: DISPATCH_SEARCH_HEDGE_AFTER; runHedgedMeaningSearch).
	// Zero, which every deployment that has not set it runs, is no hedge: a meaning statement that
	// runs out is followed by one keyword read of searchTimeoutFallbackBudget, the fallback after
	// the bound. A search at a cut keeps its own split whatever it is (searchBoundsAtACut).
	SearchHedgeAfter  time.Duration
	SearchAddedIssues bool
	// SearchOneKeywordList is DISPATCH_SEARCH_KEYWORD_LIST=one: a search of the present ranks one
	// keyword list over all kinds. Where it is false, the default, each kind has its own list.
	SearchOneKeywordList bool
	// SearchOneListRestricted is DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=one: with
	// SearchOneKeywordList, a restricted member's search that names no project ranks the one list
	// too. Where it is false, the default, that search keeps the lists of each kind.
	SearchOneListRestricted bool
	SearchConditionStops    bool
	// SearchCountedBatch is DISPATCH_SEARCH_KEYWORD_BATCH=counted: the one keyword list's first
	// look at its index takes as many rows as the word counts say it needs. Where it is false, the
	// default, pg_textsearch chooses that number.
	SearchCountedBatch bool
	// SearchListedTitles is DISPATCH_SEARCH_KEYWORD_TITLES=listed: the one keyword list first lists
	// the titles that hold every word and ranks those. Where it is false, the default, it reads the
	// index of the titles by score and passes over those that lack a word.
	SearchListedTitles bool
	// SearchItemsWorkerRuns says a worker process runs the search items worker (cmd/dispatch,
	// RunSearchItemsWorker, woken by each commit that queued a row), this process or another of
	// the same database, so a write reaches search_items within about a second of its commit.
	// Where it is false, as for every server a test builds, a search of the present drains
	// search_items_queue before it reads (drainSearchItemsBeforeSearch), so it reads every write
	// committed before it.
	SearchItemsWorkerRuns bool
}
