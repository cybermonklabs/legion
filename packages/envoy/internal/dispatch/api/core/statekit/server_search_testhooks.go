//go:build testhooks

package statekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type SearchTestHooks struct {
	meaningTestHooks

	BeforeSearchAskStates  func(ctx context.Context) error   `json:"-" dispatch:"private"`
	SearchScanned          func(displaymodel.SearchResponse) `json:"-" dispatch:"private"`
	BeforeCrossProjectRead func(ctx context.Context) error   `json:"-" dispatch:"private"`
	QueryEmbeddingEnded    func()                            `json:"-" dispatch:"private"`
}

func (h *SearchTestHooks) BeforeSearchAskStatesForAPI(ctx context.Context, display bool) error {
	if !display || h.BeforeSearchAskStates == nil {
		return nil
	}
	return h.BeforeSearchAskStates(ctx)
}

func (h *SearchTestHooks) AfterSearchScan(response displaymodel.SearchResponse) {
	if h.SearchScanned != nil {
		h.SearchScanned(response)
	}
}

func (h *SearchTestHooks) BeforeCrossProjectReadForAPI(ctx context.Context) error {
	if h.BeforeCrossProjectRead == nil {
		return nil
	}
	return h.BeforeCrossProjectRead(ctx)
}

func (h *SearchTestHooks) AfterQueryEmbedding() {
	if h.QueryEmbeddingEnded != nil {
		h.QueryEmbeddingEnded()
	}
}
