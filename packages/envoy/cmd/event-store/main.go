// Command event-store stores the notification stream in ClickHouse's events.bus with streamsink:
// a durable consumer, which it makes itself, whose batches it inserts into one replica,
// acknowledged only after the insert returns, and the reconciler that re-reads from the stream
// what the store has not accounted for and records what the stream no longer holds in
// events.gaps. It runs under natsgrant.EventStore and takes no argument.
//
// While a ClickHouse replica is down the store goes on storing in the others, which copy each part
// to it once it is back; only the reconciler's judgement of what the stream no longer holds
// waits, for the replica it reads to hold every part (clickhouse's Uncovered). While no replica
// takes an insert, the store acknowledges nothing and drops nothing: the stream keeps a message
// for 72 hours and refuses a new one rather than drop a stored one (bus's streamCfg), the store's
// lag metrics (storeMetrics) let an alert open long before, and a message the stream drops before
// the store stores it is recorded in events.gaps and, once the window has passed with no row of
// it stored, counted in event_store_lost_sequences (lossread.go).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/streamsink"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	var err error
	if len(os.Args) > 1 {
		err = fmt.Errorf("usage: event-store, with no argument; got %q", os.Args[1:])
	} else {
		err = run(ctx, log)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("event store stopped", "error", err)
		os.Exit(1)
	}
}

// captured are the subjects the store keeps of the stream it reads in full. The consumer reads
// every subject, so a sequence it delivers is accounted for whether its message is kept or not,
// and the reconciler re-reads only sequences that something removed or the store lost.
var captured = []string{"notifications.legion.>", "notifications.dispatch.>", "notifications.github.>"}

// historyBeforeEnv names the store's declaration of the stream's history before its first read
// (streamsink.HistoryBefore), written <creation time, RFC 3339 with nanoseconds>/<sequence>: the
// created and first_seq of one `nats stream info ENVOY_NOTIFICATIONS`, taken before the store
// first reads that stream and never changed. Unset or empty declares none.
const historyBeforeEnv = "EVENTSTORE_HISTORY_BEFORE"

// gapWindowEnv names how long after the reconciler first found a range missing its sequences
// begin to count as lost (defaultGapWindow). The live acceptance shortens it.
const gapWindowEnv = "EVENTSTORE_GAP_WINDOW"

// lossReadTimeoutEnv names the bound on one whole loss reading (defaultLossReadTimeout).
const lossReadTimeoutEnv = "EVENTSTORE_LOSS_READ_TIMEOUT"

// config is the store's streamsink configuration, its timing from the environment where a
// variable names it (the live acceptance shortens it) and the defaults otherwise, and its
// declared history from historyBeforeEnv.
func config() (streamsink.Config, error) {
	c := streamsink.Config{
		Stream:         bus.Stream,
		Durable:        natsgrant.EventStoreDurable,
		BatchSize:      256,
		BatchWait:      time.Second,
		AckWait:        30 * time.Second,
		ReconcileEvery: 30 * time.Second,
		// A pass may try the coverage on each of two replicas (coverageTimeout each) and then walk;
		// it reports the lag at its start, so the reports come at most 30 s + 90 s apart, and the
		// deployment's age alert (over 90 s, held five minutes) opens only after about 390 s with
		// no report: passes that stopped, never one slow pass.
		PassTimeout: 90 * time.Second,
		RetryWait:   2 * time.Second,
	}
	for name, d := range map[string]*time.Duration{
		"EVENTSTORE_BATCH_WAIT":      &c.BatchWait,
		"EVENTSTORE_ACK_WAIT":        &c.AckWait,
		"EVENTSTORE_RECONCILE_EVERY": &c.ReconcileEvery,
		"EVENTSTORE_PASS_TIMEOUT":    &c.PassTimeout,
		"EVENTSTORE_RETRY_WAIT":      &c.RetryWait,
	} {
		if v := os.Getenv(name); v != "" {
			parsed, err := time.ParseDuration(v)
			if err != nil || parsed <= 0 {
				return c, fmt.Errorf("%s must be a positive duration, got %q", name, v)
			}
			*d = parsed
		}
	}
	history, err := parseHistoryBefore(os.Getenv(historyBeforeEnv))
	if err != nil {
		return c, err
	}
	c.HistoryBefore, c.HistoryBeforeSource = history, historyBeforeEnv
	return c, nil
}

// parseHistoryBefore reads historyBeforeEnv's value: nil for an empty one, an error for any value
// that is not <RFC 3339 time>/<sequence of at least 1>.
func parseHistoryBefore(value string) (*streamsink.HistoryBefore, error) {
	if value == "" {
		return nil, nil
	}
	created, seq, ok := strings.Cut(value, "/")
	if !ok {
		return nil, fmt.Errorf("%s must be <stream created, RFC 3339>/<first sequence>, got %q", historyBeforeEnv, value)
	}
	at, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return nil, fmt.Errorf("%s: the stream's creation time %q: %w", historyBeforeEnv, created, err)
	}
	before, err := strconv.ParseUint(seq, 10, 64)
	if err != nil || before < 1 {
		return nil, fmt.Errorf("%s: the first sequence must be a whole number of at least 1, got %q", historyBeforeEnv, seq)
	}
	return &streamsink.HistoryBefore{Created: at, Seq: before}, nil
}

// connect opens the bus client with the inbox prefix of the store's grant. It returns without
// waiting for NATS (bus.WithConnectInBackground): a store started while NATS is down serves its
// metrics and waits, and Run makes its durable once the connection is made.
func connect() (*bus.Client, error) {
	urls := splitList(os.Getenv("NATS_URLS"))
	if len(urls) == 0 {
		return nil, errors.New("NATS_URLS is required")
	}
	return bus.Connect(urls, bus.WithName("event-store"), bus.WithInboxPrefix(natsgrant.EventStoreInbox), bus.WithConnectInBackground())
}

// run stores the stream until ctx ends. The bus client replaces its connection after a close, so
// each Run takes the connection anew and a closed one only starts the next.
func run(ctx context.Context, log *slog.Logger) error {
	c, err := config()
	if err != nil {
		return err
	}
	metrics := newStoreMetrics()
	c.ReportLag = metrics.reportLag
	c.ReportHistoryRefused = metrics.reportHistoryRefused
	sink, err := sinkFromEnv()
	if err != nil {
		return err
	}
	window, readTimeout, err := lossTiming()
	if err != nil {
		return err
	}
	if err := metrics.serve(ctx, log); err != nil {
		return err
	}
	// The loss reading runs on a goroutine of its own, so a slow reading never holds up the
	// consumer, and run waits for it before it returns.
	readCtx, stopReading := context.WithCancel(ctx)
	readingDone := make(chan struct{})
	go func() {
		defer close(readingDone)
		readLossEvery(readCtx, sink, c.ReconcileEvery, window, readTimeout, metrics, log)
	}()
	defer func() {
		stopReading()
		<-readingDone
	}()
	client, err := connect()
	if err != nil {
		return err
	}
	defer client.Close()
	for ctx.Err() == nil {
		js, err := jetstream.New(client.Connection())
		if err != nil {
			return err
		}
		err = streamsink.Run(ctx, js, c, sink, log)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, nats.ErrConnectionClosed) {
			return err
		}
		log.Warn("event store: the connection closed; reading again on the client's next one", "error", err)
		time.Sleep(time.Second)
	}
	return ctx.Err()
}

func sinkFromEnv() (*clickhouse, error) {
	urls := splitList(os.Getenv("CLICKHOUSE_URLS"))
	if len(urls) == 0 {
		return nil, errors.New("CLICKHOUSE_URLS is required: one address per replica, since Uncovered syncs and reads one replica at a time")
	}
	return newClickhouse(urls, os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD"), captured), nil
}

// lossTiming is the loss reading's window and its bound, from gapWindowEnv and
// lossReadTimeoutEnv, each a positive duration, or their defaults.
func lossTiming() (window, timeout time.Duration, err error) {
	window, timeout = defaultGapWindow, defaultLossReadTimeout
	for name, d := range map[string]*time.Duration{gapWindowEnv: &window, lossReadTimeoutEnv: &timeout} {
		if v := os.Getenv(name); v != "" {
			parsed, err := time.ParseDuration(v)
			if err != nil || parsed <= 0 {
				return 0, 0, fmt.Errorf("%s must be a positive duration, got %q", name, v)
			}
			*d = parsed
		}
	}
	return window, timeout, nil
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
