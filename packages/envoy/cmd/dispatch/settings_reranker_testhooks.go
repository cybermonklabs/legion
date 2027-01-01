//go:build testhooks

package main

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
)

func testReranker() rerank.Reranker { return reverseSearcher{} }

type reverseSearcher struct{}

func (reverseSearcher) Identity() string { return "reverse" }

func (reverseSearcher) Rerank(_ context.Context, _ string, in []rerank.Input) ([]int, error) {
	order := make([]int, len(in))
	for i := range order {
		order[i] = len(order) - i - 1
	}
	return order, nil
}
