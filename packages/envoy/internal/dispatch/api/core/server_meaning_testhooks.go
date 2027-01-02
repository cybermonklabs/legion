//go:build testhooks

package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type meaningTestHooks struct {
	ForceMeaningVectorWalk      bool                                                                   `json:"-" dispatch:"private"`
	MeaningVectorExactWindows   int64                                                                  `json:"-" dispatch:"private"`
	MeaningGraphTuning          func(store.MeaningGraphKind) store.MeaningGraphKind                    `json:"-" dispatch:"private"`
	MeaningArmsInline           bool                                                                   `json:"-" dispatch:"private"`
	MeaningQueueHelpers         int                                                                    `json:"-" dispatch:"private"`
	BeforeMeaningArmsOpen       func(snapshot, settings string) (string, string)                       `json:"-" dispatch:"private"`
	AfterMeaningQueueLocks      func(ctx context.Context)                                              `json:"-" dispatch:"private"`
	MeaningMissingLeftOut       bool                                                                   `json:"-" dispatch:"private"`
	MeaningFirstHelperOffShared bool                                                                   `json:"-" dispatch:"private"`
	MeaningConn0OffShared       bool                                                                   `json:"-" dispatch:"private"`
	MeaningColdUnderTimeLeft    bool                                                                   `json:"-" dispatch:"private"`
	BeforeMeaningItem           func(ctx context.Context, item MeaningItemSeen) []string               `json:"-" dispatch:"private"`
	MeaningItemRewrite          func(sql string) string                                                `json:"-" dispatch:"private"`
	MeaningWalkSettings         []MeaningSetting                                                       `json:"-" dispatch:"private"`
	MeaningFilteredTuning       func(graph string, budget MeaningFilteredBudget) MeaningFilteredBudget `json:"-" dispatch:"private"`
	MeaningFilteredSeen         func(event MeaningFilteredEvent)                                       `json:"-" dispatch:"private"`
	SearchSeenUnlimited         bool                                                                   `json:"-" dispatch:"private"`
	SearchPageInOne             bool                                                                   `json:"-" dispatch:"private"`
}

func (role MeaningRole) String() string {
	return [...]string{"conn0", "first_helper", "helper"}[role]
}

type MeaningItemSeen struct {
	Conn     int                 `json:"-" dispatch:"private"`
	Role     MeaningRole         `json:"-" dispatch:"private"`
	Kind     MeaningItemKind     `json:"-" dispatch:"private"`
	Graph    string              `json:"-" dispatch:"private"`
	Projects []string            `json:"-" dispatch:"private"`
	Cold     bool                `json:"-" dispatch:"private"`
	Filtered MeaningFilteredPath `json:"-" dispatch:"private"`
	Share    time.Duration       `json:"-" dispatch:"private"`
}

type MeaningFilteredEvent struct {
	Graph       string                 `json:"-" dispatch:"private"`
	Project     string                 `json:"-" dispatch:"private"`
	Path        MeaningFilteredPath    `json:"-" dispatch:"private"`
	Started     bool                   `json:"-" dispatch:"private"`
	Allowance   time.Duration          `json:"-" dispatch:"private"`
	Preparation time.Duration          `json:"-" dispatch:"private"`
	Outcome     MeaningFilteredOutcome `json:"-" dispatch:"private"`
}
