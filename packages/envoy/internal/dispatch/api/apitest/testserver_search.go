//go:build testhooks

package apitest

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// OnOneConnection is the wait for a second connection of a search at a past time that takes none. A
// test server has it, so that no test depends on which connections are free.
const OnOneConnection = -time.Nanosecond

type SearchTestOptions struct {
	SearchItemsWorkerRuns     bool
	Embedder                  embed.Embedder
	HedgeEmbedder             embed.Embedder
	Reranking                 core.SearchReranking
	SearchHedgeAfter          time.Duration
	SearchAddedIssues         bool
	SearchOneKeywordList      bool
	SearchOneListRestricted   bool
	KeywordListWideRows       int
	SlotWait                  time.Duration
	MeaningSlots              int
	EmbedBudget               time.Duration
	WriteSearchBudget         time.Duration
	CutStatementBound         time.Duration
	RelatedBound              time.Duration
	MeaningVectorArms         bool
	ForceMeaningVectorWalk    bool
	MeaningVectorExactWindows int64
	MeaningWalkSettings       []core.MeaningSettingForTest
	MeaningGraphTuning        func(store.MeaningGraphKind) store.MeaningGraphKind
	MeaningColdBudget         time.Duration
	MeaningQueueHelpers       int
}
