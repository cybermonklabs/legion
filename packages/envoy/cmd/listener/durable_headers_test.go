package main

import (
	"context"
	"io"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/addressedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheListenerDurableHandlesStoredHeaders(t *testing.T) {
	t.Parallel()
	const machine = "example-reader"
	consumer := bus.ListenerDurable(machine)
	addressedtest.Reader(t, natsgrant.Listener(machine, storeWords), consumer, func(client *bus.Client, handler nats.MsgHandler) (func(), error) {
		receiver := newDurableReceiver(durableReceiverOptions{
			client:    client,
			consumer:  consumer,
			bindings:  &bindEvidenceHolder{},
			undecided: newUndecidedMessages(&firstReadiness{}),
			handle:    func(_ context.Context, msg *nats.Msg) { handler(msg) },
			refused:   func(err error) { t.Errorf("the receiver refused %s: %v", consumer, err) },
			logger:    logging.NewWithWriter("test", io.Discard),
			timing:    testReceiveTiming(),
		})
		receiver.Start(nil)
		testwait.Until(t, "the receiver to receive its durable", func() (receiveState, bool) {
			state := receiver.report().State
			return state, state == receiveActive
		})
		return func() { receiver.Stop(testnats.Context(t)) }, nil
	})
}
