//go:build testhooks

package bus_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func bindCounting(t *testing.T, client *bus.Client, consumer string, count *atomic.Int32) *natsgo.Subscription {
	t.Helper()
	sub, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) {
		count.Add(1)
		_ = msg.Ack()
	})
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	return sub
}

func drainSubscription(t *testing.T, sub *natsgo.Subscription) {
	t.Helper()
	if err := sub.Drain(); err != nil {
		t.Fatalf("drain the subscription: %v", err)
	}
	waitFor(t, "the drain to end", func() bool { return !sub.IsValid() })
}

func awaitHook(t *testing.T, hooked <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the reconnect hooks to run", hooked)
}

func awaitPushBound(t *testing.T, client *bus.Client, consumer string, want bool, what string) {
	t.Helper()
	waitFor(t, what, func() bool {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && info.PushBound == want
	})
}

func publishReleaseProbe(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	ack, err := client.JS().Publish(subject, []byte(`{}`))
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	return ack.Sequence
}

func awaitPendingForTheNextBind(t *testing.T, client *bus.Client, consumer string) *natsgo.ConsumerInfo {
	t.Helper()
	info := testwait.Until(t, "the durable to count the message published since its subscriber went", func() (*natsgo.ConsumerInfo, bool) {
		read, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return nil, false
		}
		return read, read.NumPending+read.Delivered.Consumer >= 1
	})
	if info.NumPending != 1 || info.Delivered.Consumer != 0 || info.NumAckPending != 0 {
		t.Fatalf("the durable reports %d message(s) pending, %d delivered and %d awaiting an ack, want the one message pending and none delivered: a delivery to a subscriber that has gone comes back only after the ack wait (%s)",
			info.NumPending, info.Delivered.Consumer, info.NumAckPending, info.Config.AckWait)
	}
	return info
}

func TestADrainedSubscriptionIsNotBoundAgainByAReconnect(t *testing.T) {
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
			client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			consumer := allNotificationsDurable(t, client, "released", natsgo.DeliverAllPolicy)
			hooked := make(chan struct{}, 8)
			client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
				hooked <- struct{}{}
				return nil
			})

			var stopped atomic.Int32
			sub := bindCounting(t, client, consumer, &stopped)
			drained, err := client.DrainSubscription(sub)
			if err != nil {
				t.Fatalf("drain: %v", err)
			}
			if drained != sub {
				t.Fatalf("DrainSubscription drained %p, want the handle Subscribe returned (%p)", drained, sub)
			}
			waitFor(t, "the drain to end", func() bool { return !drained.IsValid() })
			awaitPushBound(t, client, consumer, false, "the durable to lose its subscriber")

			if err := tc.reconnect(client); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			awaitHook(t, hooked)
			if client.SubOKForTest() {
				t.Fatal("SubOKForTest reports a subscription bound after it was drained")
			}
			publishReleaseProbe(t, client, "notifications.github.test.released")
			info := awaitPendingForTheNextBind(t, client, consumer)
			if info.PushBound {
				t.Fatal("the reconnect bound the drained subscription to the durable again")
			}
			if got := stopped.Load(); got != 0 {
				t.Fatalf("the drained subscription's handler was handed %d message(s) after the reconnect", got)
			}

			var fresh atomic.Int32
			bindCounting(t, client, consumer, &fresh)
			testwait.Until(t, "the fresh subscription to be handed the message (the last read is how many it was handed)", func() (int32, bool) {
				handed := fresh.Load()
				return handed, handed == 1
			})
			if !client.SubOKForTest() {
				t.Fatal("SubOKForTest reports the fresh subscription unbound")
			}
			if got := stopped.Load(); got != 0 {
				t.Fatalf("the drained subscription's handler was handed %d message(s)", got)
			}
		})
	}
}

func TestDrainSubscriptionEndsWhatARestoreBoundAfterTheSubscriptionEnded(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	consumer := allNotificationsDurable(t, client, "released", natsgo.DeliverAllPolicy)
	hooked := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})

	var stopped atomic.Int32
	sub := bindCounting(t, client, consumer, &stopped)
	drainSubscription(t, sub)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	awaitHook(t, hooked)
	if !client.SubOKForTest() {
		t.Fatal("the reconnect did not bind the drained registration again; the test proves nothing")
	}
	awaitPushBound(t, client, consumer, true, "the durable to take the restore's binding")

	drained, err := client.DrainSubscription(sub)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if drained == nil || drained == sub {
		t.Fatalf("DrainSubscription drained %p, want the handle the restore bound, not the one Subscribe returned (%p)", drained, sub)
	}
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports a subscription bound after it was drained")
	}
	awaitPushBound(t, client, consumer, false, "the durable to lose its subscriber")
	publishReleaseProbe(t, client, "notifications.github.test.released")
	awaitPendingForTheNextBind(t, client, consumer)
	if got := stopped.Load(); got != 0 {
		t.Fatalf("the drained subscription's handler was handed %d message(s)", got)
	}
}

func TestDrainSubscriptionWhileTheConnectionIsDownLeavesNoPushBindingBehind(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	defer client.Close()
	direct, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect the second client: %v", err)
	}
	defer direct.Close()
	consumer := allNotificationsDurable(t, direct, "released", natsgo.DeliverAllPolicy)
	hooked := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})

	var stopped atomic.Int32
	sub := bindCounting(t, client, consumer, &stopped)
	awaitPushBound(t, direct, consumer, true, "the durable to take the subscription's binding")

	relay.refuse.Store(true)
	relay.drop()
	waitFor(t, "the client to start reconnecting", client.Conn.IsReconnecting)
	awaitPushBound(t, direct, consumer, false, "the server to let the durable go once the link dropped")
	publishReleaseProbe(t, direct, "notifications.github.test.released")

	drained, err := client.DrainSubscription(sub)
	if err != nil {
		t.Fatalf("give the subscription up while the connection is down: %v", err)
	}
	if drained != nil {
		t.Errorf("DrainSubscription returned %p to wait on; an unsubscribe leaves no handle to wait on", drained)
	}

	relay.refuse.Store(false)
	awaitHook(t, hooked)
	awaitPushBound(t, direct, consumer, false, "the durable to be left free by the give-up")
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports a subscription bound after it was given up")
	}
	if got := stopped.Load(); got != 0 {
		t.Fatalf("the given-up subscription's handler was handed %d message(s) after the reconnect", got)
	}

	awaitPendingForTheNextBind(t, direct, consumer)
	var fresh atomic.Int32
	bindCounting(t, direct, consumer, &fresh)
	testwait.Until(t, "the second client to be handed what was published meanwhile (the last read is how many messages it was handed)", func() (int32, bool) {
		handed := fresh.Load()
		return handed, handed == 1
	})
	if got := stopped.Load(); got != 0 {
		t.Fatalf("the given-up subscription's handler was handed %d message(s)", got)
	}
}

func TestDrainSubscriptionWhileTheDrainIsInFlightLeavesNoPushBindingBehind(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	defer client.Close()
	direct, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect the second client: %v", err)
	}
	defer direct.Close()
	consumer := allNotificationsDurable(t, direct, "released", natsgo.DeliverAllPolicy)
	hooked := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})

	handling := make(chan struct{}, 1)
	held := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(held) })
	defer letGo()
	var stopped atomic.Int32
	sub, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) {
		stopped.Add(1)
		_ = msg.Ack()
		handling <- struct{}{}
		<-held
	})
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	awaitPushBound(t, direct, consumer, true, "the durable to take the subscription's binding")

	publishReleaseProbe(t, direct, "notifications.github.test.held")
	testwait.Receive(t, "the handler to be handed the message that holds the drain open", handling)

	relay.arm("UNSUB")
	drained, err := client.DrainSubscription(sub)
	if err != nil {
		t.Fatalf("give the subscription up while the connection is live: %v", err)
	}
	if drained != sub {
		t.Fatalf("DrainSubscription returned %p to wait on, want the drained handle (%p): the give-up took no drain, so no drain was in flight at the drop", drained, sub)
	}
	testwait.Receive(t, "the drain's UNSUB to reach the link, so the drop lands on a drain in flight", relay.swallowed)

	relay.refuse.Store(true)
	relay.drop()
	waitFor(t, "the client to start reconnecting", client.Conn.IsReconnecting)
	awaitPushBound(t, direct, consumer, false, "the server to let the durable go once the link dropped")
	publishReleaseProbe(t, direct, "notifications.github.test.released")

	relay.refuse.Store(false)
	awaitHook(t, hooked)
	awaitPushBound(t, direct, consumer, false, "the durable to be left free by the give-up")
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports a subscription bound after it was given up")
	}

	letGo()
	waitFor(t, "the drain to end", func() bool { return !drained.IsValid() })
	if got := stopped.Load(); got != 1 {
		t.Fatalf("the given-up subscription's handler was handed %d message(s), want only the one it was held inside", got)
	}

	var fresh atomic.Int32
	bindCounting(t, direct, consumer, &fresh)
	waitFor(t, "the second client to be handed what was published meanwhile", func() bool { return fresh.Load() == 1 })
	if got := stopped.Load(); got != 1 {
		t.Fatalf("the given-up subscription's handler was handed %d message(s) after the drain ended", got)
	}
}

func TestDrainSubscriptionWhileTheConnectionIsLiveStillDrains(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	consumer := allNotificationsDurable(t, client, "released", natsgo.DeliverAllPolicy)

	var (
		handedMu sync.Mutex
		handed   = map[uint64]bool{}
	)
	handling := make(chan struct{}, 1)
	held := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(held) })
	defer letGo()
	var hold sync.Once
	sub, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil {
			handedMu.Lock()
			handed[meta.Sequence.Stream] = true
			handedMu.Unlock()
		}
		hold.Do(func() {
			handling <- struct{}{}
			<-held
		})
		_ = msg.Ack()
	})
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	awaitPushBound(t, client, consumer, true, "the durable to take the subscription's binding")
	first := publishReleaseProbe(t, client, "notifications.github.test.released")
	testwait.Receive(t, "the handler to be handed the first message, which it holds", handling)
	second := publishReleaseProbe(t, client, "notifications.github.test.released")
	testwait.Until(t, "the client to hold the second message behind the held handler", func() (string, bool) {
		pending, _, err := sub.Pending()
		return fmt.Sprintf("%d pending (%v)", pending, err), err == nil && pending >= 2
	})

	drained, err := client.DrainSubscription(sub)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if drained != sub {
		t.Fatalf("DrainSubscription returned %p to wait on, want the handle Subscribe returned (%p)", drained, sub)
	}
	letGo()
	waitFor(t, "the drain to end", func() bool { return !drained.IsValid() })
	handedMu.Lock()
	got := slices.Sorted(maps.Keys(handed))
	handedMu.Unlock()
	if !slices.Contains(got, first) || !slices.Contains(got, second) {
		t.Fatalf("the drained subscription's handler was handed stream sequences %v, want %d, which it held as the drain began, and %d, which the client held buffered behind it", got, first, second)
	}
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports a subscription bound after it was drained")
	}
}

func TestDrainSubscriptionOfAReplacedSubscriptionKeepsTheReplacement(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	replacedDurable := allNotificationsDurable(t, client, "replaced", natsgo.DeliverAllPolicy)
	replacementDurable := allNotificationsDurable(t, client, "replacement", natsgo.DeliverAllPolicy)

	var first, second atomic.Int32
	replaced := bindCounting(t, client, replacedDurable, &first)
	bindCounting(t, client, replacementDurable, &second)
	if drained, err := client.DrainSubscription(replaced); drained != nil || err != nil {
		t.Fatalf("DrainSubscription of a replaced handle = %p, %v; want nothing drained", drained, err)
	}
	if !client.SubOKForTest() {
		t.Fatal("draining a replaced handle gave up its replacement")
	}

	client.Conn.Close()
	waitFor(t, "the recovery to bind the replacement again", client.SubOKForTest)
	awaitPushBound(t, client, replacedDurable, false, "the replaced durable to lose its subscriber")
	publishReleaseProbe(t, client, "notifications.github.test.replaced")
	waitFor(t, "the replacement to be handed the message", func() bool { return second.Load() == 1 })
	if info := awaitPendingForTheNextBind(t, client, replacedDurable); info.PushBound {
		t.Fatal("the recovery bound the replaced subscription to its durable again")
	}
	if got := first.Load(); got != 0 {
		t.Fatalf("the replaced subscription's handler was handed %d message(s)", got)
	}
}

func TestDrainSubscriptionOfAReplacedCoreSubscriptionKeepsTheReplacement(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()

	const subject = "notifications.team.core-replaced"
	var first, second atomic.Int32
	replaced, err := client.SubscribeCore(subject, func(*natsgo.Msg) { first.Add(1) })
	if err != nil {
		t.Fatalf("subscribe core: %v", err)
	}
	if _, err := client.SubscribeCore(subject, func(*natsgo.Msg) { second.Add(1) }); err != nil {
		t.Fatalf("replace the core subscription: %v", err)
	}
	if drained, err := client.DrainSubscription(replaced); drained != nil || err != nil {
		t.Fatalf("DrainSubscription of a replaced core handle = %p, %v; want nothing drained", drained, err)
	}
	if !client.CoreSubOK(subject) {
		t.Fatal("draining a replaced core handle gave up its replacement")
	}

	client.Conn.Close()
	waitFor(t, "the recovery to bind the replacement again", func() bool { return client.CoreSubOK(subject) })
	waitFor(t, "the replacement to be handed a message", func() bool {
		if err := publisher.Publish(subject, []byte(`{}`)); err != nil {
			t.Fatalf("publish: %v", err)
		}
		return second.Load() > 0
	})
	if got := first.Load(); got != 0 {
		t.Fatalf("the replaced core subscription's handler was handed %d message(s)", got)
	}
}

func TestDrainSubscriptionOfACoreSubscriptionHandsOverWhatItHoldsAcrossALostConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		down bool
	}{{name: "the connection is lost during the drain"}, {name: "the connection is down before the drain", down: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := startNATS(t)
			relay := startRelayProxy(t, uri)
			client, err := bus.Connect([]string{relay.url()}, bus.Answered(t, bus.WithReconnectWait(shortReconnectWait))...)
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			defer client.Close()
			publisher := testnats.Connect(t, uri)
			defer publisher.Close()
			hooked := make(chan struct{}, 8)
			client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
				hooked <- struct{}{}
				return nil
			})

			const subject = "notifications.team.core-lost-in-drain"
			handling, held := make(chan struct{}, 2), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(held) })
			defer letGo()
			var handed atomic.Int32
			sub, err := client.SubscribeCore(subject, func(*natsgo.Msg) {
				handling <- struct{}{}
				<-held
				handed.Add(1)
			})
			if err != nil {
				t.Fatalf("subscribe core: %v", err)
			}
			if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the core subscription: %v", err)
			}
			for range 2 {
				if err := publisher.Publish(subject, []byte(`{}`)); err != nil {
					t.Fatalf("publish: %v", err)
				}
			}
			testwait.Receive(t, "the handler to be handed the first message, which it holds", handling)
			testwait.Until(t, "the client to hold the second message behind the held handler", func() (string, bool) {
				pending, _, err := sub.Pending()
				return fmt.Sprintf("%d pending (%v)", pending, err), err == nil && pending == 2
			})
			drain := func() {
				t.Helper()
				if drained, err := client.DrainSubscription(sub); drained != sub || err != nil {
					t.Fatalf("DrainSubscription = %p, %v; want the handle SubscribeCore returned (%p) draining", drained, err, sub)
				}
			}
			if !tc.down {
				drain()
			}
			relay.refuse.Store(true)
			relay.drop()
			waitFor(t, "the client to start reconnecting", client.Conn.IsReconnecting)
			if tc.down {
				drain()
			}
			relay.refuse.Store(false)
			awaitHook(t, hooked)
			letGo()
			waitFor(t, "the drain to end", func() bool { return !sub.IsValid() })
			if got := handed.Load(); got != 2 {
				t.Fatalf("the drained core subscription's handler was handed %d message(s), want the two it held before the connection was lost", got)
			}
			if client.CoreSubOK(subject) {
				t.Fatal("CoreSubOK reports a core subscription bound after it was drained")
			}
			waitFor(t, "the server to hold no subscription for the drained registration", func() bool { return len(subscriptionsOn(t, srv, subject)) == 0 })
		})
	}
}

type restoreLatch struct {
	begun, resumed chan struct{}
}

func (l restoreLatch) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte("envoy nats resubscribing")) {
		l.begun <- struct{}{}
		<-l.resumed
	}
	return len(line), nil
}

func TestDrainSubscriptionEndsWhatARestoreInFlightBindsForACoreSubscription(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	latch := restoreLatch{begun: make(chan struct{}, 1), resumed: make(chan struct{})}
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithLogger(slog.New(slog.NewTextHandler(latch, nil))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	resume := sync.OnceFunc(func() { close(latch.resumed) })
	defer resume()

	const subject = "notifications.team.core-restore-in-flight"
	sub, err := client.SubscribeCore(subject, func(*natsgo.Msg) {})
	if err != nil {
		t.Fatalf("subscribe core: %v", err)
	}
	client.Conn.Close()
	testwait.Receive(t, "the recovery to begin the restore of the core subscription", latch.begun)

	type answer struct {
		drained *natsgo.Subscription
		err     error
	}
	callers, answered := make(chan uint64, 1), make(chan answer, 1)
	go func() {
		callers <- goroutinetest.ID()
		drained, err := client.DrainSubscription(sub)
		answered <- answer{drained, err}
	}()
	caller := testwait.Receive(t, "the call of DrainSubscription to start", callers)
	testwait.UntilBeforeAnswer(t, "it waited for the restore in flight", "DrainSubscription", answered, func() (string, bool) {
		trace, _ := goroutinetest.Trace(caller)
		return trace, strings.Contains(trace, "/internal/bus.(*Client).awaitBindLocked(")
	})
	resume()
	got := testwait.Receive(t, "DrainSubscription to return once the restore ended", answered)
	if got.err != nil || got.drained == nil || got.drained == sub {
		t.Fatalf("DrainSubscription drained %p (%v), want the handle the restore bound, not the one SubscribeCore returned (%p)", got.drained, got.err, sub)
	}
	waitFor(t, "the drain to end", func() bool { return !got.drained.IsValid() })
	waitFor(t, "the server to hold no subscription for the retired registration", func() bool { return len(subscriptionsOn(t, srv, subject)) == 0 })
	if client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK reports a core subscription bound after its registration was retired")
	}
}

func subscribeAbsent(t *testing.T, client *bus.Client, name string, count *atomic.Int32) {
	t.Helper()
	sub, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: name}, func(msg *natsgo.Msg) {
		count.Add(1)
		_ = msg.Ack()
	})
	if err == nil {
		t.Fatalf("bound the durable %s before it existed (%v); the test proves nothing", name, sub)
	}
}

func TestAFailedSubscriptionReleasedIsNotBoundByAReconnect(t *testing.T) {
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
			client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			hooked := make(chan struct{}, 8)
			client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
				hooked <- struct{}{}
				return nil
			})

			var failed atomic.Int32
			subscribeAbsent(t, client, "failed", &failed)
			client.ReleaseFailed("")
			consumer := allNotificationsDurable(t, client, "failed", natsgo.DeliverAllPolicy)

			if err := tc.reconnect(client); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			awaitHook(t, hooked)
			if client.SubOKForTest() {
				t.Fatal("SubOKForTest reports a subscription bound after its failed registration was released")
			}
			publishReleaseProbe(t, client, "notifications.github.test.failed")
			info := awaitPendingForTheNextBind(t, client, consumer)
			if info.PushBound {
				t.Fatal("the reconnect bound the released failed registration to the durable")
			}
			if got := failed.Load(); got != 0 {
				t.Fatalf("the failed subscription's handler was handed %d message(s) after the reconnect", got)
			}

			var fresh atomic.Int32
			bindCounting(t, client, consumer, &fresh)
			waitFor(t, "the fresh subscription to be handed the message", func() bool { return fresh.Load() == 1 })
			if !client.SubOKForTest() {
				t.Fatal("SubOKForTest reports the fresh subscription unbound")
			}
			if got := failed.Load(); got != 0 {
				t.Fatalf("the failed subscription's handler was handed %d message(s)", got)
			}
		})
	}
}

func TestReleaseFailedUnsubscribesWhatARestoreBound(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	hooked := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})

	var failed atomic.Int32
	subscribeAbsent(t, client, "failed", &failed)
	consumer := allNotificationsDurable(t, client, "failed", natsgo.DeliverAllPolicy)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	awaitHook(t, hooked)
	if !client.SubOKForTest() {
		t.Fatal("the reconnect did not bind the failed registration; the test proves nothing")
	}
	awaitPushBound(t, client, consumer, true, "the durable to take the restore's binding")

	client.ReleaseFailed("")
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports a subscription bound after its failed registration was released")
	}
	awaitPushBound(t, client, consumer, false, "the durable to lose its subscriber")
	publishReleaseProbe(t, client, "notifications.github.test.failed")
	awaitPendingForTheNextBind(t, client, consumer)
	if got := failed.Load(); got != 0 {
		t.Fatalf("the failed subscription's handler was handed %d message(s)", got)
	}

	var fresh atomic.Int32
	bindCounting(t, client, consumer, &fresh)
	waitFor(t, "the fresh subscription to be handed the message", func() bool { return fresh.Load() == 1 })
}

func TestReleaseFailedKeepsASubscriptionThatBound(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	var failed, bound atomic.Int32
	subscribeAbsent(t, client, "later", &failed)
	consumer := allNotificationsDurable(t, client, "later", natsgo.DeliverAllPolicy)
	bindCounting(t, client, consumer, &bound)
	client.ReleaseFailed("")
	if !client.SubOKForTest() {
		t.Fatal("ReleaseFailed gave up a later Subscribe's bound subscription")
	}
	const other = "notifications.github.test.other"
	if _, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer, FilterSubject: other}, func(*natsgo.Msg) {}); !errors.Is(err, bus.ErrSubscriptionHeld) {
		t.Fatalf("subscribe on another subject: %v, want %v", err, bus.ErrSubscriptionHeld)
	}
	client.ReleaseFailed(other)
	if !client.SubOKForTest() {
		t.Fatal("ReleaseFailed of a refused subject gave up the held subscription")
	}

	client.Conn.Close()
	waitFor(t, "the recovery to bind the kept subscription again", client.SubOKForTest)
	publishReleaseProbe(t, client, "notifications.github.test.later")
	waitFor(t, "the kept subscription to be handed the message", func() bool { return bound.Load() == 1 })
	if got := failed.Load(); got != 0 {
		t.Fatalf("the failed subscription's handler was handed %d message(s)", got)
	}
}

func TestDrainSubscriptionDrainsTheHandleARestoreBound(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	consumer := allNotificationsDurable(t, client, "drained", natsgo.DeliverAllPolicy)
	hooked := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})
	var stopped atomic.Int32
	sub := bindCounting(t, client, consumer, &stopped)

	client.Conn.Close()
	awaitHook(t, hooked)
	waitFor(t, "the recovery to bind the registration again", client.SubOKForTest)
	if sub.IsValid() {
		t.Fatal("the handle Subscribe returned is still valid after its connection closed; the test proves nothing")
	}
	awaitPushBound(t, client, consumer, true, "the durable to take the recovery's binding")

	drained, err := client.DrainSubscription(sub)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if drained == nil || drained == sub {
		t.Fatalf("DrainSubscription drained %p, want the handle the recovery bound, not the one Subscribe returned (%p)", drained, sub)
	}
	waitFor(t, "the drain to end", func() bool { return !drained.IsValid() })
	awaitPushBound(t, client, consumer, false, "the durable to lose its subscriber")

	client.Conn.Close()
	awaitHook(t, hooked)
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports a subscription bound after it was drained")
	}
	publishReleaseProbe(t, client, "notifications.github.test.drained")
	info := awaitPendingForTheNextBind(t, client, consumer)
	if info.PushBound {
		t.Fatal("the recovery bound the drained registration to the durable again")
	}
	if got := stopped.Load(); got != 0 {
		t.Fatalf("the drained subscription's handler was handed %d message(s)", got)
	}

	var fresh atomic.Int32
	bindCounting(t, client, consumer, &fresh)
	waitFor(t, "the fresh subscription to be handed the message", func() bool { return fresh.Load() == 1 })
	if got := stopped.Load(); got != 0 {
		t.Fatalf("the drained subscription's handler was handed %d message(s)", got)
	}
}
