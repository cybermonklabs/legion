package main

import (
	"context"
	"errors"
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
// none of those calls (natsgrant.Dispatch, its consumer-grant answer no), make no create call; the
// shared listener whose answer is yes makes one.
func TestOnlyAListenerThatHoldsTheConsumerCallsCreatesClickHousesDurable(t *testing.T) {
	t.Parallel()
	granted := func(context.Context) bool { return true }
	refused := func(context.Context) bool { return false }
	for _, row := range []struct {
		name  string
		edge  *edgeGrant
		host  bool
		holds func(context.Context) bool
		asked int
	}{
		{"an edge listener", &edgeGrant{}, false, granted, 0},
		{"a host's listener", nil, true, granted, 0},
		{"the listener beside envoy-dispatch, whose user holds no consumer call", nil, false, refused, 0},
		{"a shared listener whose user holds the consumer calls", nil, false, granted, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			creates := &countedCreates{}
			asked := ensureClickHouseDurable(t.Context(), row.edge, row.host, row.holds, creates)
			if creates.asked != row.asked || asked != (row.asked == 1) {
				t.Fatalf("the start asked for the durable %d times (reported %t), want %d", creates.asked, asked, row.asked)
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

	if ensureClickHouseDurable(ctx, nil, false, dispatchDelivery.holdsConsumerGrant, dispatch) {
		t.Fatal("the listener beside envoy-dispatch asked for ClickHouse's durable")
	}
	if log := server.Log(); strings.Contains(log, bus.ClickHouseDurable) {
		t.Fatalf("the server saw a request naming %s from the listener beside envoy-dispatch:\n%s", bus.ClickHouseDurable, log)
	}
	if _, err := listener.JS().ConsumerInfo(bus.Stream, bus.ClickHouseDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the durable after the dispatch listener's start: %v, want none", err)
	}

	if !ensureClickHouseDurable(ctx, nil, false, listenerDelivery.holdsConsumerGrant, listener) {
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
