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
<<<<<<< HEAD
	SearchLogKey                []byte                                                                 `json:"-" dispatch:"private"`
	SearchPipeline              string                                                                 `json:"-" dispatch:"private"`
	SearchRecordFailures        *metrics.Counter                                                       `json:"-" dispatch:"private"`
	SearchDegraded              *metrics.Counter                                                       `json:"-" dispatch:"private"`
	SearchIntakeRelayRefusals   *metrics.FixedCounter                                                  `json:"-" dispatch:"private"`
	HedgeFailing                atomic.Bool                                                            `json:"-" dispatch:"private"`
	ForceMeaningVectorWalk      bool                                                                   `json:"-" dispatch:"private"`
	MeaningArmsInline           bool                                                                   `json:"-" dispatch:"private"`
	MeaningArmsExport           string                                                                 `json:"-" dispatch:"private"`
	BeforeMeaningArmsOpen       func(snapshot, settings string) (string, string)                       `json:"-" dispatch:"private"`
	MeaningArmsAcquire          time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningQueueHelpers         int                                                                    `json:"-" dispatch:"private"`
	MeaningColdBudget           time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningShareReserve         time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningGraphTuning          func(store.MeaningGraphKind) store.MeaningGraphKind                    `json:"-" dispatch:"private"`
	MeaningWalkSettings         []MeaningSetting                                                       `json:"-" dispatch:"private"`
	MeaningFirstHelperOffShared bool                                                                   `json:"-" dispatch:"private"`
	MeaningConn0OffShared       bool                                                                   `json:"-" dispatch:"private"`
	AfterMeaningQueueLocks      func(ctx context.Context)                                              `json:"-" dispatch:"private"`
	BeforeMeaningItem           func(ctx context.Context, item MeaningItemSeen) []string               `json:"-" dispatch:"private"`
	MeaningFilteredTuning       func(graph string, budget MeaningFilteredBudget) MeaningFilteredBudget `json:"-" dispatch:"private"`
	MeaningFilteredSeen         func(event MeaningFilteredEvent)                                       `json:"-" dispatch:"private"`
	MeaningItemRewrite          func(sql string) string                                                `json:"-" dispatch:"private"`
	MeaningColdUnderTimeLeft    bool                                                                   `json:"-" dispatch:"private"`
	MeaningMissingLeftOut       bool                                                                   `json:"-" dispatch:"private"`
	MeaningSlots                MeaningSlots                                                           `json:"-" dispatch:"private"`
	MeaningSlotsOnce            sync.Once                                                              `json:"-" dispatch:"private"`
	SuggestionTimeout           time.Duration                                                          `json:"-" dispatch:"private"`
	CrossProjectWait            time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningBound                time.Duration                                                          `json:"-" dispatch:"private"`
	WriteSearchBudget           time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningVectorExactWindows   int64                                                                  `json:"-" dispatch:"private"`
	KeywordListWideRows         int                                                                    `json:"-" dispatch:"private"`
	KeywordListLookedRows       int                                                                    `json:"-" dispatch:"private"`
	SearchFallbackBudget        time.Duration                                                          `json:"-" dispatch:"private"`
	SlotWait                    time.Duration                                                          `json:"-" dispatch:"private"`
	SearchBound                 time.Duration                                                          `json:"-" dispatch:"private"`
	EmbedBudget                 time.Duration                                                          `json:"-" dispatch:"private"`
	SearchCutKeywordBudget      time.Duration                                                          `json:"-" dispatch:"private"`
	CutStatementBound           time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningStatementBound       time.Duration                                                          `json:"-" dispatch:"private"`
	SearchBesideWait            time.Duration                                                          `json:"-" dispatch:"private"`
	RelatedRecordRetrying       atomic.Int32                                                           `json:"-" dispatch:"private"`
	MeaningVectorsFill          fillRecordRead                                                         `json:"-" dispatch:"private"`
	KeywordListReady            fillRecordRead                                                         `json:"-" dispatch:"private"`
	SearchReadSettled           atomic.Pointer[store.SearchRead]                                       `json:"-" dispatch:"private"`
=======
	SearchLogKey           []byte                           `json:"-" dispatch:"private"`
	SearchPipeline         string                           `json:"-" dispatch:"private"`
	SearchRecordFailures   *metrics.Counter                 `json:"-" dispatch:"private"`
	SearchDegraded         *metrics.Counter                 `json:"-" dispatch:"private"`
	HedgeFailing           atomic.Bool                      `json:"-" dispatch:"private"`
	MeaningArmsExport      string                           `json:"-" dispatch:"private"`
	MeaningArmsAcquire     time.Duration                    `json:"-" dispatch:"private"`
	MeaningColdBudget      time.Duration                    `json:"-" dispatch:"private"`
	MeaningShareReserve    time.Duration                    `json:"-" dispatch:"private"`
	MeaningSlots           MeaningSlots                     `json:"-" dispatch:"private"`
	MeaningSlotsOnce       sync.Once                        `json:"-" dispatch:"private"`
	NearestAsks            compare.Finder                   `json:"-" dispatch:"private"`
	NearestTurns           *semaphore.Weighted              `json:"-" dispatch:"private"`
	NearestTurnsOnce       sync.Once                        `json:"-" dispatch:"private"`
	AskTurns               *semaphore.Weighted              `json:"-" dispatch:"private"`
	AskTurnsOnce           sync.Once                        `json:"-" dispatch:"private"`
	SuggestionTimeout      time.Duration                    `json:"-" dispatch:"private"`
	CrossProjectWait       time.Duration                    `json:"-" dispatch:"private"`
	MeaningBound           time.Duration                    `json:"-" dispatch:"private"`
	WriteSearchBudget      time.Duration                    `json:"-" dispatch:"private"`
	KeywordListWideRows    int                              `json:"-" dispatch:"private"`
	KeywordListLookedRows  int                              `json:"-" dispatch:"private"`
	SearchFallbackBudget   time.Duration                    `json:"-" dispatch:"private"`
	SlotWait               time.Duration                    `json:"-" dispatch:"private"`
	SearchBound            time.Duration                    `json:"-" dispatch:"private"`
	EmbedBudget            time.Duration                    `json:"-" dispatch:"private"`
	SearchCutKeywordBudget time.Duration                    `json:"-" dispatch:"private"`
	CutStatementBound      time.Duration                    `json:"-" dispatch:"private"`
	MeaningStatementBound  time.Duration                    `json:"-" dispatch:"private"`
	SearchBesideWait       time.Duration                    `json:"-" dispatch:"private"`
	RelatedRecordRetrying  atomic.Int32                     `json:"-" dispatch:"private"`
	MeaningVectorsFill     fillRecordRead                   `json:"-" dispatch:"private"`
	KeywordListReady       fillRecordRead                   `json:"-" dispatch:"private"`
	SearchReadSettled      atomic.Pointer[store.SearchRead] `json:"-" dispatch:"private"`
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
}

type MeaningSetting struct {
	Name, Value, Restore string `json:"-" dispatch:"private"`
}
