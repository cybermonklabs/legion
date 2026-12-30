package main

import (
	"context"
	"log/slog"
)

type clickHouseDurableCreator interface {
	EnsureClickHouseDurable(ctx context.Context) error
}

func ensureClickHouseDurable(ctx context.Context, logger *slog.Logger, edge *edgeGrant, host bool, holds func(context.Context) (bool, error), client clickHouseDurableCreator) (asked, unread bool) {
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
	_ = client.EnsureClickHouseDurable(ctx)
	return true, false
}
