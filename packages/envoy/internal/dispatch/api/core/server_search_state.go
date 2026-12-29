package core

import (
	"context"

	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerSearchState struct {
	SearchLogKey           []byte
	SearchPipeline         string
	SearchRecordFailures   *metrics.Counter
	BeforeSearchAskStates  func(ctx context.Context) error
	SearchScanned          func(displaymodel.SearchResponse)
	MeaningSlots           meaningSlots
	MeaningSlotsOnce       sync.Once
	SuggestionTimeout      time.Duration
	BeforeCrossProjectRead func(ctx context.Context) error
	CrossProjectWait       time.Duration
	MeaningBound           time.Duration
	KeepLosingKeywordRead  bool
	SearchFallbackBudget   time.Duration
	SlotWait               time.Duration
	SearchBound            time.Duration
	SearchCutKeywordBudget time.Duration
	CutStatementBound      time.Duration
	TermStats              singleflight.Group
	RelatedRecordRetrying  atomic.Int32
	// searchReadSettled is how a search of the present finds its keyword candidates, once a search
	// has read that no index of the database's ranking is missing (searchRead): nothing drops one
	// at run time, and a process that ranks with BM25 or that will never rank with it changes no
	// ranker, so no later search reads the catalog again.
	SearchReadSettled atomic.Pointer[store.SearchRead]
}
