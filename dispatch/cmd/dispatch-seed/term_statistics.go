package main

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func buildEverySearchTermStats(ctx context.Context, pool *store.Pool) error {
	_, err := search.RefreshEverySearchTermStats(ctx, pool, &search.SearchTermStatsSkip{})
	return err
}
