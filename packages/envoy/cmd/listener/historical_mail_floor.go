package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
)

const historicalMailFloorCommand = "serve-historical-mail-floor"

const historicalMailFloorReady = "historical mailbox floor ready"

func serveHistoricalMailFloor(ctx context.Context, cfg config.Service, edge *edgeGrant, client *bus.Client) (*nats.Subscription, error) {
	if edge != nil || cfg.HostListener || cfg.NoSessionConsumerGrant {
		return nil, nil
	}
	return client.ServeHistoricalMailFloor(ctx)
}

func runHistoricalMailFloor(args []string, stdout, stderr io.Writer) int {
	const usage = "usage: envoy-listener serve-historical-mail-floor\nRun with the cluster listener's NATS grant. It answers Dispatch's historical mailbox floor requests and nothing else:\nit relays nothing, changes no consumer and acknowledges nothing.\n"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := config.Load(9020)
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not load the listener settings:", err)
		return 1
	}
	client, err := bus.Connect(cfg.NATSURLs, bus.WithName("envoy-"+historicalMailFloorCommand),
		bus.WithConsumerNames(cfg.ConsumerNames), bus.WithStreamMessageReads())
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not connect to the listener's notification broker")
		return 1
	}
	defer client.Close()
	return serveHistoricalMailFloorOnly(ctx, client, stdout, stderr)
}

func serveHistoricalMailFloorOnly(ctx context.Context, client *bus.Client, stdout, stderr io.Writer) int {
	sub, err := client.ServeHistoricalMailFloor(ctx)
	if err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "could not subscribe to the historical mailbox floor:", err)
		return 1
	}
	defer sub.Unsubscribe()
	if err := acceptedFloorSubscription(ctx, client.Connection()); err != nil {
		fmt.Fprintln(stderr, historicalMailFloorCommand, "the server did not accept the floor subscription:", err)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, historicalMailFloorReady); err != nil {
		return 1
	}
	<-ctx.Done()
	return 0
}

func acceptedFloorSubscription(ctx context.Context, conn *nats.Conn) error {
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := conn.FlushWithContext(ready); err != nil {
		return err
	}
	if err := conn.LastError(); errors.Is(err, nats.ErrPermissionViolation) &&
		strings.Contains(err.Error(), `Subscription to "`+bus.HistoricalMailFloorSubject+`"`) {
		return err
	}
	return nil
}
