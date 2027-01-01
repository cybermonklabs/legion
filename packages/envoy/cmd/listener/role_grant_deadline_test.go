package main

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// One handover's grant probe gets no answer. A second caller that loses its receive term must
// return without waiting for the first handover's context to end, with no grant and its own
// context's error, as a probe that drew no answer returns.
func TestATakeoverGrantWaiterStopsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.CONSUMER.LIST."+bus.Stream)
	delivery, err := connectSessionDelivery([]string{relay.URL()}, 0, client, logging.NewWithWriter("test", io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delivery.close)
	relay.Arm(2)
	first, stopFirst := context.WithCancel(testwait.Context(t))
	defer stopFirst()
	probe := make(chan struct{}, 1)
	go func() { _, _ = delivery.holdsConsumerGrant(first); probe <- struct{}{} }()
	testwait.Eventually(t, "the first grant probe to be sent and left unanswered", func() bool { return relay.Sent() == 1 })

	second, stopSecond := context.WithCancel(t.Context())
	stopSecond()
	type grantAnswer struct {
		granted bool
		err     error
	}
	answer := make(chan grantAnswer, 1)
	go func() { granted, err := delivery.holdsConsumerGrant(second); answer <- grantAnswer{granted, err} }()
	select {
	case got := <-answer:
		if got.granted {
			t.Fatal("the canceled grant waiter returned true while the probe drew no answer")
		}
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("the canceled grant waiter returned %v, want its context's error", got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("the canceled grant waiter still waits for the first handover's outstanding grant probe")
	case <-probe:
		t.Fatal("the first probe returned before its context ended")
	}
}
