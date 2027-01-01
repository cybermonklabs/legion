package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
	"github.com/nats-io/nats.go"
)

func openIntakeRepeatGuard(ctx context.Context, client *bus.Client, replicas int, logger *slog.Logger) *webhook.RepeatGuard {
	bucket := topology.WebhookHandledBucket
	var mu sync.Mutex
	var current *nats.Conn
	var bound bus.KeyValue
	open := func(ctx context.Context) (bus.KeyValue, error) {
		mu.Lock()
		defer mu.Unlock()
		conn := client.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, nats.ErrConnectionClosed
		}
		if current == conn {
			return bound, nil
		}
		js, err := bus.JetStreamOn(conn, nats.MaxWait(bus.RequestTimeout))
		if err != nil {
			return bus.KeyValue{}, err
		}
		var kv bus.KeyValue
		if client.StreamsOperatorMade() {
			kv, err = bus.OpenKeyValue(ctx, conn, js, bucket)
		} else {
			kv, err = bus.EnsureKeyValue(ctx, conn, js, topology.WebhookHandledConfig(replicas))
			if err == nil {
				err = bus.RaiseMaxAge(ctx, conn, js, bucket, topology.WebhookHandledMaxAge)
			}
		}
		if err != nil {
			return bus.KeyValue{}, err
		}
		info, err := js.StreamInfo("KV_"+bucket, nats.Context(ctx))
		eventline.APIError("openIntakeRepeatGuard", "STREAM.INFO", err)
		if err != nil {
			return bus.KeyValue{}, err
		}
		if age := info.Config.MaxAge; age != topology.WebhookHandledMaxAge {
			return bus.KeyValue{}, fmt.Errorf("%s retention %s does not match %s", bucket, age, topology.WebhookHandledMaxAge)
		}
		if info.Config.MaxBytes < topology.WebhookHandledMaxBytes {
			return bus.KeyValue{}, fmt.Errorf("%s max_bytes is %d, need at least %d", bucket, info.Config.MaxBytes, topology.WebhookHandledMaxBytes)
		}
		if info.Config.Discard != nats.DiscardNew || info.Config.DiscardNewPerSubject {
			return bus.KeyValue{}, fmt.Errorf("%s must discard new writes at capacity and allow updates to an existing key", bucket)
		}
		client.KeepBucket(bucket)
		current, bound = conn, kv
		return bound, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := open(ctx); err != nil {
		logger.Warn("webhook repeat records unavailable; intake deliveries will retry", "bucket", bucket, "error", err)
	}
	return webhook.NewRepeatGuard(open)
}
