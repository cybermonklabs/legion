package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	command := run
	switch {
	case len(os.Args) == 2 && os.Args[1] == "history":
		command = runHistory
	case len(os.Args) == 3 && os.Args[1] == "history" && os.Args[2] == "windows":
		command = runHistoryWindows
	case len(os.Args) == 4 && os.Args[1] == "history" && os.Args[2] == "windows" && os.Args[3] == "--dry-run":
		command = runHistoryWindowsDryRun
	case len(os.Args) > 1:
		fmt.Fprintln(os.Stderr, "usage: event-store [history [windows [--dry-run]]]")
		os.Exit(2)
	}
	if err := command(ctx); err != nil {
		slog.Error("event store stopped", "error", err)
		os.Exit(1)
	}
}

// run stores the notification stream with the configuration the environment names until ctx
// ends.
func run(ctx context.Context) error {
	natsURLs := splitList(os.Getenv("NATS_URLS"))
	replicas := splitList(os.Getenv("CLICKHOUSE_URLS"))
	if len(natsURLs) == 0 || len(replicas) == 0 {
		return errors.New("NATS_URLS and CLICKHOUSE_URLS are required")
	}
	client, err := bus.Connect(natsURLs, bus.WithName("event-store"), bus.WithInboxPrefix(natsgrant.EventStoreInbox))
	if err != nil {
		return err
	}
	defer client.Close()
	t := defaultTiming()
	ch := newClickhouse(replicas, os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD"), t)
	return newWriter(clientStream(client), captureFilters, ch, t).serve(ctx)
}

// clientStream reads streamName through client, whose JetStream context it takes anew for each
// read, since the client replaces its connection after a close.
func clientStream(client *bus.Client) natsStream {
	return natsStream{name: streamName, js: func() nats.JetStreamContext { return client.JS() }, get: client.NextStoredMessage}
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

// serve runs p's loop here and the tail's in its own goroutine, so neither waits on the other,
// until ctx ends.
func (w *writer) serve(ctx context.Context) error {
	var wg sync.WaitGroup
	wg.Go(func() { w.tailLoop(ctx) })
	defer wg.Wait()
	w.roundLoop(ctx)
	return nil
}

// roundLoop runs setup, then p's steps until any error, which sends it back to setup. While rule
// 1 has stopped the writer it stores nothing and runs rule 1's checks again every stopRecheck.
func (w *writer) roundLoop(ctx context.Context) {
	ready := false
	for ctx.Err() == nil {
		if stop := w.ch.stopped(); stop != nil {
			if !pause(ctx, w.timing.stopRecheck) {
				return
			}
			if err := w.ch.recheck(ctx); err != nil {
				slog.Error("the writer stays stopped", "error", err)
				continue
			}
			slog.Info("rule 1's checks pass again; the writer resumes")
			ready = false
			continue
		}
		if !ready {
			if err := w.setup(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Error("event store setup", "error", err)
				if !errors.As(err, new(stopError)) {
					pause(ctx, w.timing.setupRetry)
				}
				continue
			}
			ready = true
		}
		wait, err := w.step(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error("event store round; back to setup", "error", err)
			ready = false
			continue
		}
		pause(ctx, wait)
	}
}

// step runs what p's loop runs next: one window of a newest-first re-read while one waits,
// otherwise one round of p and, when it is due, the refresh of the keys the stream no longer
// carries. It returns how long the loop waits before the next step.
func (w *writer) step(ctx context.Context) (time.Duration, error) {
	if w.rereading() {
		out, err := w.rereadWindow(ctx)
		if err != nil {
			return 0, err
		}
		if out.stalled {
			return w.timing.catchUpRetry, nil
		}
		return 0, nil
	}
	out, err := w.round(ctx)
	if err != nil {
		return 0, err
	}
	if !time.Now().Before(w.refreshAt) {
		if _, err := w.refresh(ctx); err != nil {
			slog.Warn("refresh of the keys the stream no longer carries", "error", err)
		}
	}
	switch {
	case out.missed:
		return w.timing.catchUpRetry, nil
	case out.more:
		return 0, nil
	}
	return w.timing.roundPace, nil
}

func pause(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
