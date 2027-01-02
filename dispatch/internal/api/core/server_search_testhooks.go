//go:build testhooks

package core

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
)

type searchTestHooks struct {
	meaningTestHooks

	BeforeSearchAskStates  func(ctx context.Context) error   `json:"-" dispatch:"private"`
	SearchScanned          func(displaymodel.SearchResponse) `json:"-" dispatch:"private"`
	BeforeCrossProjectRead func(ctx context.Context) error   `json:"-" dispatch:"private"`
	QueryEmbeddingEnded    func()                            `json:"-" dispatch:"private"`
}

func (h *searchTestHooks) BeforeSearchAskStatesForAPI(ctx context.Context, display bool) error {
	if !display || h.BeforeSearchAskStates == nil {
		return nil
	}
	return h.BeforeSearchAskStates(ctx)
}

func (h *searchTestHooks) AfterSearchScan(response displaymodel.SearchResponse) {
	if h.SearchScanned != nil {
		h.SearchScanned(response)
	}
}

func (h *searchTestHooks) BeforeCrossProjectReadForAPI(ctx context.Context) error {
	if h.BeforeCrossProjectRead == nil {
		return nil
	}
	return h.BeforeCrossProjectRead(ctx)
}

func (h *searchTestHooks) AfterQueryEmbedding() {
	if h.QueryEmbeddingEnded != nil {
		h.QueryEmbeddingEnded()
	}
}
