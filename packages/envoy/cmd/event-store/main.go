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

// setupRunsNextLog is the line the loop logs for each error that makes setup due again. The live
// acceptance counts it in a writer process's output, so a change of its words reaches those counts.
const setupRunsNextLog = "event store; setup runs next"

// roundLoop runs p's loop until ctx ends. While rule 1 has stopped the writer it stores nothing
// and runs rule 1's checks again every stopRecheck.
func (w *writer) roundLoop(ctx context.Context) {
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
			w.setupDue = true
			continue
		}
		wait, err := w.next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error(setupRunsNextLog, "error", err)
		}
		pause(ctx, wait)
	}
}

// next runs setup when it is due, then one step of p's loop; an error of either makes setup due
// again. It returns how long the loop waits before the next call.
func (w *writer) next(ctx context.Context) (time.Duration, error) {
	if w.setupDue {
		if err := w.setup(ctx); err != nil {
			if errors.As(err, new(stopError)) {
				return 0, err
			}
			return w.timing.setupRetry, err
		}
		w.setupDue = false
	}
	wait, err := w.step(ctx)
	if err != nil {
		w.setupDue = true
		return 0, err
	}
	return wait, nil
}

// step runs what p's loop runs next: one window of a newest-first re-read while one waits,
// otherwise one round of p and, when it is due, the refresh of the keys the stream no longer
// carries. A window that no address stored runs the round too, so the round's checks of the
// stream and the store go on while the re-read waits for an insert to land. It returns how long
// the loop waits before the next step.
func (w *writer) step(ctx context.Context) (time.Duration, error) {
	stalled := false
	if w.rereading() {
		out, err := w.rereadWindow(ctx)
		if err != nil {
			return 0, err
		}
		if !out.stalled {
			return 0, nil
		}
		stalled = true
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
	case stalled || out.missed:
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
