package main

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

func boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, bus.RequestTimeout)
}

func durableInfo(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	info, err := client.JS().ConsumerInfo(bus.Stream, durable, nats.Context(ctx))
	eventline.APIError("durableInfo", "CONSUMER.INFO", err)
	return info, err
}

func durableInfoCounted(ctx context.Context, client *bus.Client, durable string) (info *nats.ConsumerInfo, counting bool, err error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if client.ConsumerNames() == consumernames.ModeFresh {
		watched, counted := bus.WatchCounting(ctx)
		info, err := durableInfo(watched, client, durable)
		return info, counted.Load(), err
	}
	return client.ConsumerInfoCounted(bus.Stream, durable, nats.Context(ctx))
}

func durableInfoWithTime(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, time.Time, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	return client.ConsumerInfoWithTime(bus.Stream, durable, nats.Context(ctx))
}
