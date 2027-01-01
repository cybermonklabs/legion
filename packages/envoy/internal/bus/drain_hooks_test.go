//go:build testhooks

package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestDrainDoesNotWaitForABindInFlight(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.Answered(t, bus.WithReconnectWait(shortReconnectWait), bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	const consumer = "drain-bind-in-flight"
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: natsgo.NewInbox(),
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}); err != nil {
		t.Fatalf("add the durable: %v", err)
	}
	bound := make(chan error, 1)
	proxy.arm("$JS.API.CONSUMER.INFO.")
	go func() {
		_, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) { _ = msg.Ack() })
		bound <- err
	}()
	waitFor(t, "the bind's consumer lookup to reach the link", func() bool {
		failIfReturned(t, "the bind", "its consumer lookup reached the link", bound)
		select {
		case <-proxy.swallowed:
			return true
		default:
			return false
		}
	})
	proxy.drop()
	waitFor(t, "the connection to reconnect in place", func() bool {
		return client.Connected() && client.Conn.Stats().Reconnects > 0
	})
	select {
	case err := <-bound:
		t.Fatalf("the bind returned before the drain (%v), so nothing was in flight", err)
	default:
	}

	testwait.Returns(t, "Drain to return with the bind in flight", func() { err = client.Drain(5 * time.Second) })
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if err := testwait.Receive(t, "the bind in flight to end once Drain closed the connection", bound); !errors.Is(err, natsgo.ErrConnectionClosed) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the bind in flight at the drain ended with %v, want %v from the close, not a lookup that waited out its time", err, natsgo.ErrConnectionClosed)
	}
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports the durable bound after the drain")
	}
}
