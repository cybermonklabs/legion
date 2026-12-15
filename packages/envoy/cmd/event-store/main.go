package main

import (
	"context"
	"errors"
	"fmt"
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
	command := commandOf(os.Args[1:])
	if command == nil {
		fmt.Fprintln(os.Stderr, "usage: event-store [code-survival]")
		os.Exit(2)
	}
	if err := command(ctx); err != nil {
		slog.Error("event store stopped", "error", err)
		os.Exit(1)
	}
}

// commandOf answers what args run, nil for args it does not know: the writer, which runs for no
// args, must not start under a job's credentials because the job's name was misspelled.
func commandOf(args []string) func(context.Context) error {
	command := run
	switch {
	case len(args) == 1 && args[0] == "code-survival":
		command = runCodeSurvival
	case len(args) > 0:
		return nil
	}
	return command
}

func run(ctx context.Context) error {
	natsURLs := splitList(os.Getenv("NATS_URLS"))
	replicas := splitList(os.Getenv("CLICKHOUSE_URLS"))
	if len(natsURLs) == 0 || len(replicas) == 0 {
		return errors.New("NATS_URLS and CLICKHOUSE_URLS are required")
	}
	client, w, err := newWriter(natsURLs, replicas)
	if err != nil {
		return err
	}
	defer client.Close()
	for ctx.Err() == nil {
		if err := w.serve(ctx); err != nil && ctx.Err() == nil {
			if errors.As(err, new(configError)) {
				return err
			}
			slog.Error("event store", "error", err)
			pause(ctx, time.Second)
		}
	}
	return nil
}

// newWriter connects to NATS as the event store and builds the writer over replicas, with the
// ClickHouse login the environment names. The caller closes the client.
func newWriter(natsURLs, replicas []string) (*bus.Client, writer, error) {
	client, err := bus.Connect(natsURLs, bus.WithName("event-store"), bus.WithInboxPrefix(natsgrant.EventStoreInbox))
	if err != nil {
		return nil, writer{}, err
	}
	return client, writer{js: client.JS(), stored: client.NextStoredMessage, clickhouse: clickhouse{urls: replicas, user: os.Getenv("CLICKHOUSE_USER"), password: os.Getenv("CLICKHOUSE_PASSWORD"), client: &http.Client{Timeout: 30 * time.Second}}}, nil
}

func splitList(value string) []string {
	var items []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// readBackWait is how long a fetch waits for delivered messages between two batches of a
// read-back, which then goes on.
const readBackWait = 100 * time.Millisecond

// serve runs setup and then consumes until any failure, which sends the writer back to setup: a
// durable found gone, a restored or recreated stream, and a ClickHouse failure among them. A
// read-back setup started runs a batch at a time between fetches, so messages published meanwhile
// are stored as they arrive; the coverage check waits until it ends.
func (w *writer) serve(ctx context.Context) error {
	if err := w.setup(ctx); err != nil {
		return fmt.Errorf("set up: %w", err)
	}
	sub, err := w.js.PullSubscribe("", "", nats.Bind(streamName, natsgrant.EventStoreDurable))
	if err != nil {
		return fmt.Errorf("bind consumer: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	nextCheck := time.Now()
	for ctx.Err() == nil {
		wait := time.Second
		if w.readBack != nil {
			if err := w.readBackStep(ctx); err != nil {
				return fmt.Errorf("read back: %w", err)
			}
			wait = readBackWait
		} else if !time.Now().Before(nextCheck) {
			if err := w.checkCoverage(ctx); err != nil {
				return fmt.Errorf("check stream coverage: %w", err)
			}
			nextCheck = time.Now().Add(time.Minute)
		}
		batch, err := sub.Fetch(fetchBatch, nats.MaxWait(wait))
		if err != nil && !errors.Is(err, nats.ErrTimeout) {
			return fmt.Errorf("pull messages: %w", err)
		}
		if err := w.insertAndAck(ctx, batch); err != nil {
			return fmt.Errorf("insert batch: %w", err)
		}
	}
	return nil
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
