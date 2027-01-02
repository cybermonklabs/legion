//go:build testhooks

package core

import (
	"context"
	"sync/atomic"
)

type issuesTestHooks struct {
	NewIssueOverride atomic.Pointer[NewIssueSettings] `json:"-" dispatch:"private"`

	AfterIssueLoad         func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	AfterCloseWorkflowRead func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	AfterCloseSettlement   func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	StatusChangeAfterStep  func(ctx context.Context, step int)   `json:"-" dispatch:"private"`
}

func (h *issuesTestHooks) AfterIssueLoadForAPI(ctx context.Context, key string) {
	if h.AfterIssueLoad != nil {
		h.AfterIssueLoad(ctx, key)
	}
}

func (h *issuesTestHooks) AfterCloseWorkflowReadForAPI(ctx context.Context, key string) {
	if h.AfterCloseWorkflowRead != nil {
		h.AfterCloseWorkflowRead(ctx, key)
	}
}

func (h *issuesTestHooks) AfterCloseSettlementForAPI(ctx context.Context, key string) {
	if h.AfterCloseSettlement != nil {
		h.AfterCloseSettlement(ctx, key)
	}
}

func (h *issuesTestHooks) RunAfterStatusChangeStep(ctx context.Context, step int) {
	if h.StatusChangeAfterStep != nil {
		h.StatusChangeAfterStep(ctx, step)
	}
}

type restoredAsksKey struct{}

// WithRestoredAsks returns a context whose ask repair writes the asks that it restored to restored.
func WithRestoredAsks(ctx context.Context, restored *[]string) context.Context {
	return context.WithValue(ctx, restoredAsksKey{}, restored)
}

func (*issuesTestHooks) AfterAskRepair(ctx context.Context, restored []string) {
	if into, asked := ctx.Value(restoredAsksKey{}).(*[]string); asked {
		*into = restored
	}
}
