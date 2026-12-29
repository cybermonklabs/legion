package main

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheListenerDurableHandlesStoredHeaders(t *testing.T) {
	t.Parallel()
	const machine = "example-reader"
	consumer := bus.ListenerDurable(machine)
	bustest.AddressedReader(t, natsgrant.Listener(machine), consumer, func(client *bus.Client, handler nats.MsgHandler) (*nats.Subscription, error) {
		return startListenerSubscription(t.Context(), client, consumer, handler, nil)
	})
}
