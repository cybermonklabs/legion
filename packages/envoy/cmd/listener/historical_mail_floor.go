package main

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
)

func serveHistoricalMailFloor(ctx context.Context, cfg config.Service, edge *edgeGrant, client *bus.Client) (*nats.Subscription, error) {
	if edge != nil || cfg.HostListener || cfg.NoSessionConsumerGrant {
		return nil, nil
	}
	return client.ServeHistoricalMailFloor(ctx)
}
