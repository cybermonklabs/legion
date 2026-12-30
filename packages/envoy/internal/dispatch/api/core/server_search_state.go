package core

import (
	"context"

	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerSearchState struct {
	SearchLogKey           []byte                            `json:"-" dispatch:"private"`
	SearchPipeline         string                            `json:"-" dispatch:"private"`
	SearchRecordFailures   *metrics.Counter                  `json:"-" dispatch:"private"`
	SearchDegraded         *metrics.Counter                  `json:"-" dispatch:"private"`
	HedgeFailing           atomic.Bool                       `json:"-" dispatch:"private"`
	BeforeSearchAskStates  func(ctx context.Context) error   `json:"-" dispatch:"private"`
	SearchScanned          func(displaymodel.SearchResponse) `json:"-" dispatch:"private"`
	MeaningSlots           meaningSlots                      `json:"-" dispatch:"private"`
	MeaningSlotsOnce       sync.Once                         `json:"-" dispatch:"private"`
	NearestTurns           *semaphore.Weighted               `json:"-" dispatch:"private"`
	NearestTurnsOnce       sync.Once                         `json:"-" dispatch:"private"`
	SuggestionTimeout      time.Duration                     `json:"-" dispatch:"private"`
	BeforeCrossProjectRead func(ctx context.Context) error   `json:"-" dispatch:"private"`
	CrossProjectWait       time.Duration                     `json:"-" dispatch:"private"`
	MeaningBound           time.Duration                     `json:"-" dispatch:"private"`
	WriteSearchBudget      time.Duration                     `json:"-" dispatch:"private"`
	KeepLosingKeywordRead  bool                              `json:"-" dispatch:"private"`
	SearchFallbackBudget   time.Duration                     `json:"-" dispatch:"private"`
	SlotWait               time.Duration                     `json:"-" dispatch:"private"`
	SearchBound            time.Duration                     `json:"-" dispatch:"private"`
	EmbedBudget            time.Duration                     `json:"-" dispatch:"private"`
	SearchCutKeywordBudget time.Duration                     `json:"-" dispatch:"private"`
	CutStatementBound      time.Duration                     `json:"-" dispatch:"private"`
	MeaningStatementBound  time.Duration                     `json:"-" dispatch:"private"`
	RelatedRecordRetrying  atomic.Int32                      `json:"-" dispatch:"private"`
	SearchReadSettled      atomic.Pointer[store.SearchRead]  `json:"-" dispatch:"private"`
}
