package main

import "context"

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
// answer makes once per refusal episode anyway, and a host's listener asks nothing. It reports
// whether it asked for the durable; the create logs its own failure and ends no start.
func ensureClickHouseDurable(ctx context.Context, edge *edgeGrant, host bool, holds func(context.Context) bool, client clickHouseDurableCreator) bool {
	if edge != nil || host || !holds(ctx) {
		return false
	}
	_ = client.EnsureClickHouseDurable(ctx)
	return true
}
