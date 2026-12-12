package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("event store stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	urls := os.Getenv("NATS_URLS")
	endpoint := os.Getenv("CLICKHOUSE_URL")
	if strings.TrimSpace(urls) == "" || strings.TrimSpace(endpoint) == "" {
		return errors.New("NATS_URLS and CLICKHOUSE_URL are required")
	}
	client, err := bus.Connect(strings.Split(urls, ","), bus.WithName("event-store"), bus.WithInboxPrefix(natsgrant.EventStoreInbox))
	if err != nil {
		return err
	}
	defer client.Close()
	w := writer{js: client.JS(), clickhouse: clickhouse{url: endpoint, user: os.Getenv("CLICKHOUSE_USER"), password: os.Getenv("CLICKHOUSE_PASSWORD"), client: &http.Client{Timeout: 30 * time.Second}}}
	for ctx.Err() == nil {
		if err = w.initializeCheckpoint(ctx); err != nil {
			slog.Error("load checkpoint", "error", err)
			if !pause(ctx, time.Second) {
				break
			}
			continue
		}
		_, err = w.js.AddConsumer(streamName, &nats.ConsumerConfig{Durable: natsgrant.EventStoreDurable, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckExplicitPolicy, FilterSubjects: []string{"notifications.legion.*.state", "notifications.legion.*.worker", "notifications.legion.wake", "notifications.dispatch.>", "notifications.github.>"}, AckWait: 10 * time.Second}, nats.Context(ctx))
		if err != nil {
			slog.Error("create consumer", "error", err)
			if !pause(ctx, time.Second) {
				break
			}
			continue
		}
		sub, err := w.js.PullSubscribe("", "", nats.Bind(streamName, natsgrant.EventStoreDurable))
		if err != nil {
			slog.Error("bind consumer", "error", err)
			if !pause(ctx, time.Second) {
				break
			}
			continue
		}
		w.consume(ctx, sub)
		_ = sub.Unsubscribe()
	}
	return nil
}

func (w *writer) streamChanged(ctx context.Context) bool {
	info, err := w.js.StreamInfo(streamName, nats.Context(ctx))
	if err != nil {
		return false
	}
	changed, err := streamReset(info, w.incarnation, w.lastSeen)
	return err != nil || changed
}

func (w *writer) consume(ctx context.Context, sub *nats.Subscription) {
	nextCheck := time.Now()
	for ctx.Err() == nil {
		if !time.Now().Before(nextCheck) {
			if err := w.checkCoverage(ctx); errors.Is(err, errStreamRecreated) || errors.Is(err, bus.ErrNoStreamID) {
				return
			} else if err != nil {
				slog.Error("check stream coverage", "error", err)
			}
			nextCheck = time.Now().Add(time.Minute)
		}
		batch, err := sub.Fetch(256, nats.MaxWait(time.Second))
		if err != nil && !errors.Is(err, nats.ErrTimeout) {
			if w.streamChanged(ctx) {
				return
			}
			slog.Error("pull messages", "error", err)
			if !pause(ctx, time.Second) {
				return
			}
			continue
		}
		for len(batch) > 0 && ctx.Err() == nil {
			err = w.insertAndAck(ctx, batch)
			if err == nil {
				break
			}
			if errors.Is(err, errStreamRecreated) {
				return
			}
			var ackErr *acknowledgementError
			if errors.As(err, &ackErr) && w.streamChanged(ctx) {
				return
			}
			slog.Error("insert batch", "error", err)
			if !time.Now().Before(nextCheck) {
				if checkErr := w.checkCoverage(ctx); errors.Is(checkErr, errStreamRecreated) || errors.Is(checkErr, bus.ErrNoStreamID) {
					return
				} else if checkErr != nil {
					slog.Error("check stream coverage", "error", checkErr)
				}
				nextCheck = time.Now().Add(time.Minute)
			}
			if !pause(ctx, time.Second) {
				return
			}
		}
	}
}

func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
