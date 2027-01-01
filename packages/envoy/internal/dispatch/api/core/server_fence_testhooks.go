//go:build testhooks

package core

import "context"

type fenceTestHooks struct {
	FenceMounted         func(name string)                     `json:"-" dispatch:"private"`
	AfterFenceCheck      func()                                `json:"-" dispatch:"private"`
	AfterCloseSettlement func(ctx context.Context, key string) `json:"-" dispatch:"private"`
}

func (h *fenceTestHooks) RunBeforeFenceMount(name string) {
	if h.FenceMounted != nil {
		h.FenceMounted(name)
	}
}

func (h *fenceTestHooks) RunAfterFenceCheck() {
	if h.AfterFenceCheck != nil {
		h.AfterFenceCheck()
	}
}

func (h *fenceTestHooks) AfterCloseSettlementForAPI(ctx context.Context, key string) {
	if h.AfterCloseSettlement != nil {
		h.AfterCloseSettlement(ctx, key)
	}
}
