//go:build testhooks

package bus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client whose JetStream registration cannot bind, since another connection holds its durable
// bound (waitOutHeldDurable), keeps that registration unbound while its core subscription already
// delivers. A recovery onto a new connection in that window must restore the core subscription
// though the durable still refuses the bind: nothing else re-subscribes it.
func TestACoreSubscriptionRecoversWhileTheJetStreamOneCannotBind(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()
	waitOutHeldDurable(t, client, uri)

	var received atomic.Int32
	if _, err := client.SubscribeCore("notifications.role.held-durable", func(*natsgo.Msg) { received.Add(1) }); err != nil {
		t.Fatalf("subscribe core role lane: %v", err)
	}

	client.Conn.Close()
	flushes, release := clock.WithShownDeadline(testwait.Context(t))
	t.Cleanup(release)
	waitFor(t, "core role subscription to recover beside a durable that refuses the bind", func() bool {
		if err := publisher.Publish("notifications.role.held-durable", []byte("recovered")); err != nil {
			t.Fatalf("publish to the core role lane: %v", err)
		}
		if err := publisher.FlushWithContext(flushes); err != nil {
			if testwait.PastGiveUp(flushes) {
				return false
			}
			t.Fatalf("flush the core role publish: %v", err)
		}
		return received.Load() > 0
	})
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports the durable bound while another connection holds it")
	}
}

// The reconnect hooks re-point state no subscription holds, a listener's interest, session and
// role stores among it, at the connection the bus now has. That state is read whether or not a
// registration of the client can bind, and a JetStream one whose durable another connection holds
// bound cannot, so the hooks run once at each reconnect and on each replacement connection
// whatever that restore returned: gated on it, a replaced connection left every store on the
// closed one until the durable bound.
func TestReconnectHooksRunWhileTheDurableCannotBind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reconnect func(*bus.Client) error
	}{
		{name: "in place", reconnect: func(client *bus.Client) error { return client.Conn.ForceReconnect() }},
		{name: "replaced connection", reconnect: func(client *bus.Client) error {
			client.Conn.Close()
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, uri := startNATS(t)
			clientLogs := captureBusLogs()
			start := time.Now()
			clock := clocktest.New(start)
			client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			waitOutHeldDurable(t, client, uri)
			hooked := make(chan *natsgo.Conn, 8)
			client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
				hooked <- conn
				return nil
			})
			logs := clientLogs.fromHere()
			if err := tc.reconnect(client); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			if conn := testwait.Receive(t, "the reconnect hook to run while the durable refuses the bind", hooked); conn != client.Conn {
				t.Fatal("the reconnect hook ran on a connection the client no longer has")
			}
			if client.SubOKForTest() {
				t.Fatal("SubOKForTest reports the durable bound while another connection holds it")
			}
			now := start
			for _, backOff := range recoveryBackOffs[:2] {
				now = now.Add(backOff)
				clock.AwaitArmedAt(t, fmt.Sprintf("the recovery's back-off ending %s after the reconnect", now.Sub(start)), now)
				clock.Set(now)
			}
			waitFor(t, "the recovery's third attempt at the refused restore", func() bool {
				return slices.Contains(logs.attempts("ERROR", "envoy nats recovery resubscribe failed"), 3)
			})
			if runs := len(hooked); runs != 0 {
				t.Fatalf("the reconnect hook ran %d more time(s) for one reconnect", runs)
			}
			if line := logs.lineAt("ERROR", "consumer is already bound"); !strings.Contains(line, "resubscribe failed") {
				t.Fatalf("the refused restore was not logged as a resubscribe failure at ERROR; first ERROR line: %q", logs.errorLine())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestReconnectHooksRunOneAtATimeOnceForEachEventBetweenRuns(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	clientLogs := captureBusLogs()
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	waitOutHeldDurable(t, client, uri)
	var runs, running, mostAtOnce atomic.Int32
	entered := make(chan uint64, 8)
	release := make(chan struct{}, 8)
	defer close(release)
	ended := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		runs.Add(1)
		now := running.Add(1)
		for most := mostAtOnce.Load(); now > most; most = mostAtOnce.Load() {
			if mostAtOnce.CompareAndSwap(most, now) {
				break
			}
		}
		entered <- goroutinetest.ID()
		<-release
		running.Add(-1)
		ended <- struct{}{}
		return nil
	})

	client.Conn.Close()
	recovery := testwait.Receive(t, "the hooks to run on the connection the recovery dialed", entered)
	release <- struct{}{}
	testwait.Receive(t, "the run on the connection the recovery dialed to end", ended)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the replacement in place: %v", err)
	}
	testwait.Receive(t, "the hooks to run for the in-place reconnect", entered)
	backoff := start.Add(recoveryBackOffs[0])
	clock.AwaitArmedAt(t, "the recovery's back-off after its first attempt", backoff)
	clock.Set(backoff)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", recovery)
	testwait.Until(t, "the recovery's next attempt to wait in rewatch for the reconnect's run (the last read is its goroutine)", func() (string, bool) {
		if most := mostAtOnce.Load(); most > 1 {
			t.Fatalf("the recovery's attempt ran the hooks beside the reconnect's run: %d runs at once, want one at a time", most)
		}
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, fmt.Sprintf("goroutine %d ", recovery)) {
				return trace, strings.HasPrefix(trace, header) && strings.Contains(trace, "/internal/bus.(*Client).rewatchWithin(")
			}
		}
		return "the recovery's goroutine has returned", false
	})
	release <- struct{}{}
	testwait.Receive(t, "the reconnect's run to end", ended)
	afterRun := clientLogs.fromHere()
	next := backoff.Add(recoveryBackOffs[1])
	clock.AwaitArmedAt(t, "the recovery's back-off after its attempt during the reconnect's run", next)
	clock.Set(next)
	waitFor(t, "a recovery attempt begun after the reconnect's run to log its refused restore", func() bool {
		begun := afterRun.attempts("INFO", "envoy nats recovery attempt")
		return len(begun) > 0 && slices.Contains(afterRun.attempts("ERROR", "envoy nats recovery resubscribe failed"), begun[0])
	})
	if got, most := runs.Load(), mostAtOnce.Load(); got != 2 || most != 1 {
		t.Fatalf("the hooks ran %d time(s) for two connection events between runs, at most %d at once; want 2 runs, one at a time", got, most)
	}
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports the durable bound while another connection holds it")
	}
}

// If this test fails because it is brittle, delete it.
func TestAConnectionThatClosesAsARecoveryEndsIsRecovered(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	closes := make(chan uint64, 4)
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClosedHook(func() { closes <- goroutinetest.ID() }), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	running := make(chan *natsgo.Conn, 1)
	finish := make(chan struct{})
	var runs atomic.Int32
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		if runs.Add(1) == 1 {
			running <- conn
			<-finish
		}
		return nil
	})

	client.Conn.Close()
	dialed := testwait.Receive(t, "the recovery to run the hooks on the connection it dialed", running)
	testwait.Receive(t, "the client's handling of the first connection's close", closes)
	dialed.Close()
	callbacks := testwait.Receive(t, "the client's handling of the close of the connection the recovery dialed", closes)
	header := fmt.Sprintf("goroutine %d ", callbacks)
	started := fmt.Sprintf("created by %s in goroutine %d\n", bus.RunEventWorkName, callbacks)
	waitFor(t, "the closed connection's recovery to return, the first recovery still running", func() bool {
		return !slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
			return strings.HasPrefix(trace, header) || strings.Contains(trace, started)
		})
	})
	close(finish)
	waitForRecovery(t, clock, "the client to replace the connection that closed as the recovery ended", client.Connected)
	if client.Conn == dialed {
		t.Fatal("the client still holds the connection that closed")
	}
}

// reconnect hooks do not wait for it. A reconnect can lose that request, the consumer lookup a
// bind without nats.SkipConsumerLookup sends, which JetStream then waits out for 10 s; a restore
// that waited for the bind left the state the hooks move on the old watchers for those 10 s.
func TestAnInPlaceReconnectDoesNotWaitForABindInFlight(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	sent := startSentRecorder(t, proxy.url())
	clientLogs := captureBusLogs()
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{sent.url()}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	const consumer = "bind-in-flight"
	deliverSubject := natsgo.NewInbox()
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: deliverSubject,
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}); err != nil {
		t.Fatalf("add the durable: %v", err)
	}
	var bindReturned atomic.Bool
	hooked := make(chan bool, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- bindReturned.Load()
		return nil
	})
	const subject, markerSubject = "notifications.github.test.bind-in-flight", "notifications.github.test.bind-in-flight-marker"
	var delivered, markers atomic.Int32
	bound := make(chan error, 1)

	logs := clientLogs.fromHere()
	proxy.arm("$JS.API.CONSUMER.INFO.")
	giveUp := testwait.Context(t)
	go func() {
		_, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) {
			if msg.Subject == markerSubject {
				markers.Add(1)
			} else {
				delivered.Add(1)
			}
			_ = msg.Ack()
		})
		bindReturned.Store(true)
		if err == nil || !testwait.PastGiveUp(giveUp) {
			bound <- err
		}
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
	reply := sent.lastReplyTo(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer)
	proxy.drop()

	if returned := testwait.Receive(t, "the reconnect hooks to run", hooked); returned {
		t.Fatalf("the reconnect hooks ran once the bind in flight had given up (%v); want them run while it was still in flight", testwait.Receive(t, "the bind's error", bound))
	}
	admin := testnats.Connect(t, uri)
	unserved := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	err = testwait.Until(t, "the bind whose lookup was lost to return once the lookup is answered", func() (error, bool) {
		select {
		case err := <-bound:
			return err, true
		default:
		}
		if err := admin.Publish(reply, unserved); err != nil {
			t.Fatalf("answer the lost lookup: %v", err)
		}
		return nil, false
	})
	if err == nil {
		t.Fatal("the bind whose lookup the link lost succeeded, so nothing was in flight across the reconnect")
	}

	waitForRecovery(t, clock, "the recovery to bind the registration the lost bind left", client.SubOKForTest)
	data, _ := json.Marshal(map[string]string{"test": "bind-in-flight"})
	if _, err := client.JS().Publish(subject, data); err != nil {
		t.Fatalf("publish: %v", err)
	}
	waitFor(t, "the message to reach the bound registration", func() bool { return delivered.Load() >= 1 })
	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(markerSubject, data)
		return err
	}, &markers)
	if count := delivered.Load(); count != 1 {
		t.Fatalf("the message reached the handler %d times; want once, from one binding", count)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a reconnect that left a registration to its bind in flight logged an error: %s", line)
	}
	if line := logs.lineAt("INFO", "envoy nats resubscribe left to the bind in flight"); line == "" {
		t.Fatal("the restore never logged the registration it left to the bind in flight")
	}
}

// TestSubOKForTest_AfterSubscribe verifies SubOKForTest is true after subscribing.
func TestSubOKForTest_AfterSubscribe(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	if client.SubOKForTest() {
		t.Fatal("the client reported a healthy subscription before subscribing")
	}

	subscribeAllNotifications(t, client, "sub-ok", func(msg *natsgo.Msg) {
		_ = msg.Ack()
	})

	if !client.SubOKForTest() {
		t.Fatal("SubOKForTest should be true after Subscribe")
	}
}

func TestRecovery_AtMostOneSubscription(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	const marker = "notifications.github.test.dedup-marker"
	var received, markers atomic.Int32
	subscribeAllNotifications(t, client, "dedup-sub-test", func(msg *natsgo.Msg) {
		if msg.Subject == marker {
			markers.Add(1)
		} else {
			received.Add(1)
		}
		_ = msg.Ack()
	})
	deliverSubject := deliverSubjectOf(t, client, "dedup-sub-test")

	client.Conn.Close()
	waitForRecovery(t, clock, "first recovery", client.SubOKForTest)

	client.Conn.Close()
	waitForRecovery(t, clock, "second recovery", client.SubOKForTest)

	received.Store(0)
	data, _ := json.Marshal(map[string]string{"test": "dedup"})
	_, err = client.JS().Publish("notifications.github.test.dedup", data)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	waitFor(t, "message delivered", func() bool {
		return received.Load() >= 1
	})

	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(marker, data)
		return err
	}, &markers)
	if count := received.Load(); count != 1 {
		t.Fatalf("expected exactly 1 delivery (at-most-one subscription), got %d", count)
	}
}
