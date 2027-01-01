package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func buildEverySearchTermStats(ctx context.Context, pool *store.Pool) error {
	_, err := search.RefreshEverySearchTermStats(ctx, pool, &search.SearchTermStatsSkip{})
	return err
}
