//go:build testhooks

package statekit

import (
	"context"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/answerkit"
)

type IssuesTestHooks struct {
	NewIssueOverride atomic.Pointer[answerkit.NewIssueSettings] `json:"-" dispatch:"private"`

	AfterIssueLoad        func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	AfterCloseSettlement  func(ctx context.Context, key string) `json:"-" dispatch:"private"`
	StatusChangeAfterStep func(ctx context.Context, step int)   `json:"-" dispatch:"private"`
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
