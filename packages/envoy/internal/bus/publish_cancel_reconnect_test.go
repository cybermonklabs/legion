//go:build testhooks

package bus_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type reconnectWaitFixture struct {
	proxy    *relayProxy
	client   *bus.Client
	received *nats.Subscription
	envelope contracts.Envelope
	onTick   atomic.Pointer[func()]
}

func newReconnectWaitFixture(t *testing.T, name string) *reconnectWaitFixture {
	t.Helper()
	uri := testnats.URL(t)
	f := &reconnectWaitFixture{proxy: startRelayProxy(t, uri)}
	client, err := bus.ConnectOwningStream([]string{f.proxy.url()}, bus.Answered(t, bus.WithReconnectWait(shortReconnectWait), bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))), bus.WithReconnectWaitTick(func() {
		if tick := f.onTick.Load(); tick != nil {
			(*tick)()
		}
	}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	f.client = client
	topic := contracts.RoleTopicPrefix + name
	subscriber := testnats.Connect(t, uri)
	t.Cleanup(subscriber.Close)
	f.received, err = subscriber.SubscribeSync(topic)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	f.envelope = contracts.Envelope{
		EventID:        "evt-" + name,
		Source:         "agent",
		SourceEventID:  "source-" + name,
		Topic:          topic,
		DedupeKey:      "publish." + name,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "published for a caller that left during the reconnect",
		TraceID:        "trace-" + name,
	}
	return f
}

func (f *reconnectWaitFixture) startPublishWhileReconnecting(t *testing.T, ctx context.Context, onTick func()) <-chan error {
	t.Helper()
	f.proxy.refuse.Store(true)
	f.proxy.drop()
	waitFor(t, "the client to start reconnecting", f.client.Conn.IsReconnecting)
	f.onTick.Store(&onTick)
	answer := make(chan error, 1)
	go func() { answer <- f.client.PublishWithin(ctx, f.envelope) }()
	return answer
}

func (f *reconnectWaitFixture) awaitAnswer(t *testing.T, answer <-chan error) error {
	t.Helper()
	defer f.onTick.Store(nil)
	return testwait.Receive(t, "the publish to return", answer)
}

func (f *reconnectWaitFixture) requireNothingReceived(t *testing.T, what string, publishErr error) {
	t.Helper()
	if err := f.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publisher's connection: %v", err)
	}
	marker := "the marker published after " + what
	if err := f.client.Conn.Publish(f.envelope.Topic, []byte(marker)); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	message, err := f.received.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the subscriber received nothing, not even the marker published after %s: %v", what, err)
	}
	if string(message.Data) != marker {
		t.Fatalf("the subscriber received %s from %s before the marker (publish answered %v)", string(message.Data), what, publishErr)
	}
}

func TestAPublishCancelledWhileWaitingForAReconnectSendsNothing(t *testing.T) {
	t.Parallel()
	f := newReconnectWaitFixture(t, "cancel-while-reconnecting")

	publishDuringReconnect := func(ctx context.Context, release func()) error {
		t.Helper()
		waiting := make(chan struct{})
		var once sync.Once
		answer := f.startPublishWhileReconnecting(t, ctx, func() { once.Do(func() { close(waiting) }) })
		select {
		case <-waiting:
		case err := <-answer:
			t.Fatalf("the publish answered %v without entering the reconnect wait", err)
		case <-testwait.Context(t).Done():
			t.Fatal("the publish had not entered the reconnect wait by the test's deadline")
		}
		release()
		f.proxy.refuse.Store(false)
		err := f.awaitAnswer(t, answer)
		waitFor(t, "the client to reconnect", f.client.Conn.IsConnected)
		return err
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	publishErr := publishDuringReconnect(ctx, cancel)
	f.requireNothingReceived(t, "a publish cancelled during the reconnect wait", publishErr)
	if !errors.Is(publishErr, context.Canceled) {
		t.Fatalf("publish cancelled during the reconnect wait = %v, want an error naming %v", publishErr, context.Canceled)
	}

	if err := publishDuringReconnect(testwait.Context(t), func() {}); err != nil {
		t.Fatalf("publish under a live context released by the reconnect: %v", err)
	}
	if _, err := f.received.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the subscriber received nothing from the live publish released by the reconnect: %v", err)
	}
}

func TestAPublishCancelledAsTheReconnectCompletesSendsNothing(t *testing.T) {
	t.Parallel()
	f := newReconnectWaitFixture(t, "cancel-as-reconnected")

	publishAsTheReconnectCompletes := func(ctx context.Context, release func()) error {
		t.Helper()
		var once sync.Once
		var tickErr error
		ticked := make(chan struct{})
		answer := f.startPublishWhileReconnecting(t, ctx, func() {
			once.Do(func() {
				defer close(ticked)
				changed := f.client.ConnectionChanged()
				f.proxy.refuse.Store(false)
				tickErr = testwait.InHelper("bus", "the client to reconnect and report the reconnect", func() bool {
					select {
					case <-changed:
						return f.client.Conn.IsConnected()
					default:
						return false
					}
				})
				release()
			})
		})
		err := f.awaitAnswer(t, answer)
		select {
		case <-ticked:
		default:
			t.Fatalf("the publish answered %v without entering the reconnect wait", err)
		}
		if tickErr != nil {
			t.Fatalf("the client did not reconnect within the wait's tick: %v (publish answered %v)", tickErr, err)
		}
		return err
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	publishErr := publishAsTheReconnectCompletes(ctx, cancel)
	f.requireNothingReceived(t, "a publish cancelled as the reconnect completed", publishErr)
	if !errors.Is(publishErr, context.Canceled) {
		t.Fatalf("publish cancelled as the reconnect completed = %v, want an error naming %v", publishErr, context.Canceled)
	}

	if err := publishAsTheReconnectCompletes(testwait.Context(t), func() {}); err != nil {
		t.Fatalf("publish under a live context as the reconnect completed: %v", err)
	}
	if _, err := f.received.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the subscriber received nothing from the live publish as the reconnect completed: %v", err)
	}
}
