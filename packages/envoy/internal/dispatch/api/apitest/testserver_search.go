//go:build testhooks

package apitest

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SearchTestOptions struct {
	SearchItemsWorkerRuns     bool
	Embedder                  embed.Embedder
	HedgeEmbedder             embed.Embedder
	SearchHedgeAfter          time.Duration
	SearchAddedIssues         bool
	SearchOneKeywordList      bool
	SearchOneListRestricted   bool
	SearchCountedBatch        bool
	SearchListedTitles        bool
	KeywordListWideRows       int
	SlotWait                  time.Duration
	MeaningSlots              int
	EmbedBudget               time.Duration
	WriteSearchBudget         time.Duration
	CutStatementBound         time.Duration
	RelatedBound              time.Duration
	MeaningVectorArms         core.MeaningVectorArms
	ForceMeaningVectorWalk    bool
	MeaningVectorExactWindows int64
	MeaningWalkSettings       []core.MeaningSettingForTest
	MeaningGraphTuning        func(store.MeaningGraphKind) store.MeaningGraphKind
	MeaningColdBudget         time.Duration
	MeaningQueueHelpers       int
}
