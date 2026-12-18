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
// holds none of those calls, sends no request for the durable; its answer comes from the probe that
// answer makes once per refusal episode anyway, and a host's listener asks nothing. A no that is no
// refusal (refused, the session delivery's grantRefused, is false) is a grant read that got no
// answer: the durable is not created, and that is logged at WARN, since nothing asks again until
// the next start. It reports whether it asked for the durable; the create logs its own failure and
// ends no start.
func ensureClickHouseDurable(ctx context.Context, logger *slog.Logger, edge *edgeGrant, host bool, holds func(context.Context) bool, refused func() bool, client clickHouseDurableCreator) bool {
	if edge != nil || host {
		return false
	}
	if !holds(ctx) {
		if !refused() {
			logger.Warn("ClickHouse's durable was not created: the session consumers' grant could not be read at start; the next start tries again")
		}
		return false
	}
	_ = client.EnsureClickHouseDurable(ctx)
	return true
}
