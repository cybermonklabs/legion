//go:build testhooks

package statekit

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/answerkit"
)

type IssuesTestHooks struct {
	NewIssueOverride atomic.Pointer[answerkit.NewIssueSettings] `json:"-" dispatch:"private"`

	TimelineOptionalBudget atomic.Int64 `json:"-" dispatch:"private"`

	AfterIssueLoad        func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	AfterCloseSettlement  func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	StatusChangeAfterStep func(ctx context.Context, step int)   `json:"-" dispatch:"private"`
}

// TimelineOptionalBudgetOf answers the budget of a timeline's optional reads: the one a test stored in
// TimelineOptionalBudget, where it stored one, and budget otherwise. A negative one puts their
// deadline in the past.
func (h *IssuesTestHooks) TimelineOptionalBudgetOf(budget time.Duration) time.Duration {
	if set := h.TimelineOptionalBudget.Load(); set != 0 {
		return time.Duration(set)
	}
	return budget
}

func (h *IssuesTestHooks) AfterIssueLoadForAPI(ctx context.Context, key string) {
	if h.AfterIssueLoad != nil {
		h.AfterIssueLoad(ctx, key)
	}
}

func (h *IssuesTestHooks) AfterCloseSettlementForAPI(ctx context.Context, key string) {
	if h.AfterCloseSettlement != nil {
		h.AfterCloseSettlement(ctx, key)
	}
}

func (h *IssuesTestHooks) RunAfterStatusChangeStep(ctx context.Context, step int) {
	if h.StatusChangeAfterStep != nil {
		h.StatusChangeAfterStep(ctx, step)
	}
}

type restoredAsksKey struct{}

// WithRestoredAsks returns a context whose ask repair writes the asks that it restored to restored.
func WithRestoredAsks(ctx context.Context, restored *[]string) context.Context {
	return context.WithValue(ctx, restoredAsksKey{}, restored)
}

func (*IssuesTestHooks) AfterAskRepair(ctx context.Context, restored []string) {
	if into, asked := ctx.Value(restoredAsksKey{}).(*[]string); asked {
		*into = restored
	}
}
