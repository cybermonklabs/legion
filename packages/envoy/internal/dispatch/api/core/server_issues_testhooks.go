//go:build testhooks

package core

import (
	"context"
	"sync/atomic"
)

type issuesTestHooks struct {
	NewIssueOverride atomic.Pointer[NewIssueSettings] `json:"-" dispatch:"private"`

	AfterIssueLoad        func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	AfterCloseSettlement  func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	StatusChangeAfterStep func(ctx context.Context, step int)   `json:"-" dispatch:"private"`
}

func (h *issuesTestHooks) AfterIssueLoadForAPI(ctx context.Context, key string) {
	if h.AfterIssueLoad != nil {
		h.AfterIssueLoad(ctx, key)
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
