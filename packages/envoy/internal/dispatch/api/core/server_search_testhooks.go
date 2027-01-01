//go:build testhooks

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type searchTestHooks struct {
	BeforeSearchAskStates  func(ctx context.Context) error   `json:"-" dispatch:"private"`
	SearchScanned          func(displaymodel.SearchResponse) `json:"-" dispatch:"private"`
	BeforeCrossProjectRead func(ctx context.Context) error   `json:"-" dispatch:"private"`
	KeepLosingKeywordRead  bool                              `json:"-" dispatch:"private"`
}

func (h *searchTestHooks) beforeSearchAskStates(ctx context.Context, display bool) error {
	if !display || h.BeforeSearchAskStates == nil {
		return nil
	}
	return h.BeforeSearchAskStates(ctx)
}

func (h *searchTestHooks) afterSearchScan(response displaymodel.SearchResponse) {
	if h.SearchScanned != nil {
		h.SearchScanned(response)
	}
}

func (h *searchTestHooks) beforeCrossProjectRead(ctx context.Context) error {
	if h.BeforeCrossProjectRead == nil {
		return nil
	}
	return h.BeforeCrossProjectRead(ctx)
}

func (h *searchTestHooks) beforeHedgedKeywordRead(ctx context.Context) context.Context {
	if h.KeepLosingKeywordRead {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

func (h *searchTestHooks) keepsLosingKeywordRead() bool { return h.KeepLosingKeywordRead }
