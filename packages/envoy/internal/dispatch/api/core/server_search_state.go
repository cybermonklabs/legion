package core

import (
	"context"

	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerSearchState struct {
	SearchLogKey                []byte                                                                 `json:"-" dispatch:"private"`
	SearchPipeline              string                                                                 `json:"-" dispatch:"private"`
	SearchRecordFailures        *metrics.Counter                                                       `json:"-" dispatch:"private"`
	SearchDegraded              *metrics.Counter                                                       `json:"-" dispatch:"private"`
	HedgeFailing                atomic.Bool                                                            `json:"-" dispatch:"private"`
	BeforeSearchAskStates       func(ctx context.Context) error                                        `json:"-" dispatch:"private"`
	SearchScanned               func(displaymodel.SearchResponse)                                      `json:"-" dispatch:"private"`
	ForceMeaningVectorWalk      bool                                                                   `json:"-" dispatch:"private"`
	MeaningArmsInline           bool                                                                   `json:"-" dispatch:"private"`
	MeaningArmsExport           string                                                                 `json:"-" dispatch:"private"`
	BeforeMeaningArmsOpen       func(open string) string                                               `json:"-" dispatch:"private"`
	MeaningArmsAcquire          time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningQueueHelpers         int                                                                    `json:"-" dispatch:"private"`
	MeaningColdBudget           time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningShareReserve         time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningGraphTuning          func(store.MeaningGraphKind) store.MeaningGraphKind                    `json:"-" dispatch:"private"`
	MeaningWalkSettings         []meaningSetting                                                       `json:"-" dispatch:"private"`
	MeaningFirstHelperOffShared bool                                                                   `json:"-" dispatch:"private"`
	MeaningConn0OffShared       bool                                                                   `json:"-" dispatch:"private"`
	AfterMeaningQueueLocks      func(ctx context.Context)                                              `json:"-" dispatch:"private"`
	BeforeMeaningItem           func(ctx context.Context, item meaningItemSeen) []string               `json:"-" dispatch:"private"`
	MeaningFilteredTuning       func(graph string, budget meaningFilteredBudget) meaningFilteredBudget `json:"-" dispatch:"private"`
	MeaningFilteredSeen         func(event meaningFilteredEvent)                                       `json:"-" dispatch:"private"`
	MeaningItemRewrite          func(sql string) string                                                `json:"-" dispatch:"private"`
	MeaningTestsFirst           bool                                                                   `json:"-" dispatch:"private"`
	MeaningColdUnderTimeLeft    bool                                                                   `json:"-" dispatch:"private"`
	MeaningMissingLeftOut       bool                                                                   `json:"-" dispatch:"private"`
	MeaningSlots                meaningSlots                                                           `json:"-" dispatch:"private"`
	MeaningSlotsOnce            sync.Once                                                              `json:"-" dispatch:"private"`
	SuggestionTimeout           time.Duration                                                          `json:"-" dispatch:"private"`
	BeforeCrossProjectRead      func(ctx context.Context) error                                        `json:"-" dispatch:"private"`
	CrossProjectWait            time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningBound                time.Duration                                                          `json:"-" dispatch:"private"`
	WriteSearchBudget           time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningVectorExactWindows   int64                                                                  `json:"-" dispatch:"private"`
	KeepLosingKeywordRead       bool                                                                   `json:"-" dispatch:"private"`
	KeywordListWideRows         int                                                                    `json:"-" dispatch:"private"`
	KeywordListLookedRows       int                                                                    `json:"-" dispatch:"private"`
	SearchFallbackBudget        time.Duration                                                          `json:"-" dispatch:"private"`
	SlotWait                    time.Duration                                                          `json:"-" dispatch:"private"`
	SearchBound                 time.Duration                                                          `json:"-" dispatch:"private"`
	EmbedBudget                 time.Duration                                                          `json:"-" dispatch:"private"`
	SearchCutKeywordBudget      time.Duration                                                          `json:"-" dispatch:"private"`
	CutStatementBound           time.Duration                                                          `json:"-" dispatch:"private"`
	MeaningStatementBound       time.Duration                                                          `json:"-" dispatch:"private"`
	RelatedRecordRetrying       atomic.Int32                                                           `json:"-" dispatch:"private"`
	MeaningVectorsFill          fillRecordRead                                                         `json:"-" dispatch:"private"`
	KeywordListReady            fillRecordRead                                                         `json:"-" dispatch:"private"`
	SearchReadSettled           atomic.Pointer[store.SearchRead]                                       `json:"-" dispatch:"private"`
}

type meaningSetting struct{ name, value, restore string }
