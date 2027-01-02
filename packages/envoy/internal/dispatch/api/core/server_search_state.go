package core

import (
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerSearchState struct {
	SearchLogKey              []byte                           `json:"-" dispatch:"private"`
	SearchPipeline            string                           `json:"-" dispatch:"private"`
	SearchRecordFailures      *metrics.Counter                 `json:"-" dispatch:"private"`
	SearchDegraded            *metrics.Counter                 `json:"-" dispatch:"private"`
	SearchIntakeRelayRefusals *metrics.FixedCounter            `json:"-" dispatch:"private"`
	HedgeFailing              atomic.Bool                      `json:"-" dispatch:"private"`
	MeaningArmsExport         string                           `json:"-" dispatch:"private"`
	MeaningArmsAcquire        time.Duration                    `json:"-" dispatch:"private"`
	MeaningColdBudget         time.Duration                    `json:"-" dispatch:"private"`
	MeaningShareReserve       time.Duration                    `json:"-" dispatch:"private"`
	MeaningSlots              MeaningSlots                     `json:"-" dispatch:"private"`
	MeaningSlotsOnce          sync.Once                        `json:"-" dispatch:"private"`
	NearestAsks               compare.Finder                   `json:"-" dispatch:"private"`
	NearestTurns              *semaphore.Weighted              `json:"-" dispatch:"private"`
	NearestTurnsOnce          sync.Once                        `json:"-" dispatch:"private"`
	AskTurns                  *semaphore.Weighted              `json:"-" dispatch:"private"`
	AskTurnsOnce              sync.Once                        `json:"-" dispatch:"private"`
	SuggestionTimeout         time.Duration                    `json:"-" dispatch:"private"`
	CrossProjectWait          time.Duration                    `json:"-" dispatch:"private"`
	MeaningBound              time.Duration                    `json:"-" dispatch:"private"`
	WriteSearchBudget         time.Duration                    `json:"-" dispatch:"private"`
	KeywordListWideRows       int                              `json:"-" dispatch:"private"`
	KeywordListLookedRows     int                              `json:"-" dispatch:"private"`
	SearchFallbackBudget      time.Duration                    `json:"-" dispatch:"private"`
	SlotWait                  time.Duration                    `json:"-" dispatch:"private"`
	SearchBound               time.Duration                    `json:"-" dispatch:"private"`
	EmbedBudget               time.Duration                    `json:"-" dispatch:"private"`
	SearchCutKeywordBudget    time.Duration                    `json:"-" dispatch:"private"`
	CutStatementBound         time.Duration                    `json:"-" dispatch:"private"`
	MeaningStatementBound     time.Duration                    `json:"-" dispatch:"private"`
	SearchBesideWait          time.Duration                    `json:"-" dispatch:"private"`
	RelatedRecordRetrying     atomic.Int32                     `json:"-" dispatch:"private"`
	MeaningVectorsFill        fillRecordRead                   `json:"-" dispatch:"private"`
	KeywordListReady          fillRecordRead                   `json:"-" dispatch:"private"`
	SearchReadSettled         atomic.Pointer[store.SearchRead] `json:"-" dispatch:"private"`
}

type MeaningSetting struct {
	Name, Value, Restore string `json:"-" dispatch:"private"`
}
