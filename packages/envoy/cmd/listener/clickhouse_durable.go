package main

import (
	"context"
	"log/slog"
)

type clickHouseDurableCreator interface {
	EnsureClickHouseDurable(ctx context.Context) error
	MigrateClickHousePrivateRecordFilter(ctx context.Context) error
}

func ensureClickHouseDurable(ctx context.Context, logger *slog.Logger, edge *edgeGrant, host bool, holds func(context.Context) (bool, error), client clickHouseDurableCreator) (asked, incomplete bool) {
	if edge != nil || host {
		return false, false
	}
	held, err := holds(ctx)
	if err != nil {
		logger.Warn("ClickHouse's durable was not created: the session consumers' grant could not be read at start; the next start tries again", "error", err)
		return false, true
	}
	if !held {
		return false, false
	}
	if err := client.EnsureClickHouseDurable(ctx); err != nil {
		return true, true
	}
	if err := client.MigrateClickHousePrivateRecordFilter(ctx); err != nil {
		logger.Warn("ClickHouse's private record migration failed; the next start adds the filter if it is still missing", "error", err)
		return true, true
	}
	return true, false
}
