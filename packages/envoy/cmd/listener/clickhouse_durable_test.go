package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countedCreates is a clickHouseDurableCreator that counts the creates asked of it.
type countedCreates struct{ asked int }

func (c *countedCreates) EnsureClickHouseDurable(context.Context) error {
	c.asked++
	return nil
}

// Only a listener whose NATS user holds the session consumers' calls asks for ClickHouse's
// durable: an edge listener, a host's and the listener beside envoy-dispatch, whose user holds
// none of those calls (natsgrant.Dispatch, its consumer-grant answer a refusal), make no create
// call and log nothing; the shared listener whose answer is yes makes one. A no that is no refusal,
// a grant read that got no answer, makes no create call either, and is logged at WARN, since
// nothing asks again until the next start.
func TestOnlyAListenerThatHoldsTheConsumerCallsCreatesClickHousesDurable(t *testing.T) {
	t.Parallel()
	granted := func(context.Context) bool { return true }
	no := func(context.Context) bool { return false }
	isRefused := func() bool { return true }
	notRefused := func() bool { return false }
	for _, row := range []struct {
		name    string
		edge    *edgeGrant
		host    bool
		holds   func(context.Context) bool
		refused func() bool
		asked   int
		warned  bool
	}{
		{"an edge listener", &edgeGrant{}, false, granted, notRefused, 0, false},
		{"a host's listener", nil, true, granted, notRefused, 0, false},
		{"the listener beside envoy-dispatch, whose user holds no consumer call", nil, false, no, isRefused, 0, false},
		{"a listener whose grant read got no answer", nil, false, no, notRefused, 0, true},
		{"a shared listener whose user holds the consumer calls", nil, false, granted, notRefused, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			creates := &countedCreates{}
			asked := ensureClickHouseDurable(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), row.edge, row.host, row.holds, row.refused, creates)
			if creates.asked != row.asked || asked != (row.asked == 1) {
				t.Fatalf("the start asked for the durable %d times (reported %t), want %d", creates.asked, asked, row.asked)
			}
			if warned := strings.Contains(logs.String(), "level=WARN"); warned != row.warned {
				t.Fatalf("the start logged %q; want a WARN: %t", logs.String(), row.warned)
			}
		})
	}
}

// On a server that refuses the session consumers' calls to Dispatch's user (grantHub), the start
// of the listener beside envoy-dispatch, its consumer-grant answer read through its own session
// delivery as main.go reads it, sends no request for ClickHouse's durable: the server logs none,
// and no durable is made. The same start as the listener's user makes it, with its five filters.
func TestTheListenerBesideDispatchSendsNoRequestForClickHousesDurable(t *testing.T) {
	t.Parallel()
	server, listenerURL, dispatchURL := grantHub(t)
	ctx := testwait.Context(t)
	start := func(url string) (*bus.Client, *sessionDelivery) {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		delivery, err := connectSessionDelivery([]string{url}, 0, client, newListenerDeliveryHarnessOn(t, client).config.logger, heldClient(t)...)
		if err != nil {
			t.Fatalf("open the session delivery: %v", err)
		}
		t.Cleanup(delivery.close)
		awaitConsumerDeletesAtEnd(t, delivery)
		return client, delivery
	}
	listener, listenerDelivery := start(listenerURL)
	dispatch, dispatchDelivery := start(dispatchURL)

	var dispatchLogs bytes.Buffer
	if ensureClickHouseDurable(ctx, slog.New(slog.NewTextHandler(&dispatchLogs, nil)), nil, false, dispatchDelivery.holdsConsumerGrant, dispatchDelivery.grantRefused, dispatch) {
		t.Fatal("the listener beside envoy-dispatch asked for ClickHouse's durable")
	}
	if log := server.Log(); strings.Contains(log, bus.ClickHouseDurable) {
		t.Fatalf("the server saw a request naming %s from the listener beside envoy-dispatch:\n%s", bus.ClickHouseDurable, log)
	}
	if strings.Contains(dispatchLogs.String(), "level=WARN") {
		t.Fatalf("the listener beside envoy-dispatch warned of a grant it was refused, not one it could not read: %s", dispatchLogs.String())
	}
	if _, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the durable after the dispatch listener's start: %v, want none", err)
	}

	if !ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, listenerDelivery.holdsConsumerGrant, listenerDelivery.grantRefused, listener) {
		t.Fatal("the listener whose user holds the consumer calls did not ask for ClickHouse's durable")
	}
	info, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatalf("read the durable the listener made: %v", err)
	}
	if got, want := slices.Sorted(slices.Values(info.Config.FilterSubjects)), slices.Sorted(slices.Values(bus.ClickHouseFilters())); !slices.Equal(got, want) {
		t.Fatalf("the listener made the durable with filters %v, want %v", got, want)
	}
}
