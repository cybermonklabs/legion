package main

import (
	"context"
	"log/slog"
)

// clickHouseDurableCreator is what the start creates ClickHouse's durable through: the listener's
// main client (bus.Client.EnsureClickHouseDurable).
type clickHouseDurableCreator interface {
	EnsureClickHouseDurable(ctx context.Context) error
}

// ensureClickHouseDurable is the start's one create of ClickHouse's durable
// (bus.Client.EnsureClickHouseDurable, which creates it when absent and never updates it). Only a
// listener whose NATS user holds the session consumers' calls makes it: one that owns the stream
// (edge nil), is no host's, and whose consumer-grant answer (holds, the session delivery's
// holdsConsumerGrant) is yes. So the listener beside envoy-dispatch, whose user (natsgrant.Dispatch)
// holds none of those calls, sends no request for the durable: its answer is false with no error,
// and no call, where its configuration says its user holds no session-consumer grant
// (ENVOY_NO_SESSION_CONSUMER_GRANT), and else from the probe that answer makes once per refusal
// episode anyway; a host's listener asks nothing. A grant read that got no answer returns its
// error: the durable is not created, and the error is logged at WARN, since nothing asks again
// until the next start; it is never read as a refusal. It reports whether it asked for the
// durable, and whether a listener that owns the stream could not read its grant (unread); the
// create logs its own failure and ends no start.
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
