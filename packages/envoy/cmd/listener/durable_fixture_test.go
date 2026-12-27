package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func ensureListenerDurable(ctx context.Context, client *bus.Client, consumer string) (*nats.ConsumerInfo, error) {
	info, _, err := attemptListenerDurable(ctx, client, consumer, durableReceivable, nil, "")
	return info, err
}
