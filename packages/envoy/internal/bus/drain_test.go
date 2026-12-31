//go:build testhooks

package bus_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func connectWithHandler(t *testing.T, opts ...bus.ConnectOption) (client *bus.Client, release func(), finished <-chan struct{}) {
	t.Helper()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, opts...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	started := make(chan struct{})
	returned := make(chan struct{})
	if _, err := client.Conn.Subscribe("drain.in-flight", func(*natsgo.Msg) {
		close(started)
		<-held
		close(returned)
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.Conn.Publish("drain.in-flight", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	return client, release, returned
}

func TestDrainLetsAnInFlightDeliveryFinish(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := bus.MovedAtTheGiveUp(t, clocktest.New(start))
	client, release, finished := connectWithHandler(t, bus.WithClock(fake))
	const timeout = 5 * time.Second
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	fake.AwaitArmedAt(t, "the timer of Drain's wait for the close", start.Add(timeout))
	select {
	case err := <-drained:
		t.Fatalf("Drain returned (err %v) while the delivery was still in its handler, before the connection's close", err)
	default:
	}
	release()
	if err := testwait.Receive(t, "Drain to return once the delivery finished", drained); err != nil {
		t.Fatalf("drain: %v", err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("Drain returned while a delivery was still in its handler")
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned with the connection still open")
	}
}

func TestDrainClosesTheConnectionAtItsDeadline(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := bus.MovedAtTheGiveUp(t, clocktest.New(start))
	client, release, _ := connectWithHandler(t, bus.WithClock(fake))
	const timeout = 200 * time.Millisecond
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	err := bus.EndsOnlyAt(t, fake, start.Add(timeout), "the drain of the connection the handler holds", drained)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain error = %v, want deadline exceeded", err)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned at its deadline with the connection still open")
	}
}

func TestDrainDoesNotReconnect(t *testing.T) {
	t.Parallel()
	clientLogs := captureBusLogs()
	const name = "drain-does-not-reconnect"
	client, release, _ := connectWithHandler(t, bus.WithName(name), bus.WithLogger(clientLogs.logger), bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
	release()
	if _, err := client.SubscribeCore("notifications.role.>", func(*natsgo.Msg) {}, "drain-test"); err != nil {
		t.Fatalf("subscribe role lane: %v", err)
	}
	var err error
	testwait.Returns(t, "Drain to return once the connection drained", func() { err = client.Drain(5 * time.Second) })
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	waitFor(t, "the recovery the drain's close started to end", func() bool {
		return clientLogs.count(name, "envoy nats recovery cancelled") > 0 ||
			clientLogs.count(name, "envoy nats recovery successful") > 0 ||
			clientLogs.count(name, "envoy nats recovery: already healthy") > 0
	})
	if client.Connected() {
		t.Fatal("the client reconnected after Drain closed its connection")
	}
	if !client.Conn.IsClosed() {
		t.Fatal("the connection Drain closed is open again")
	}
}

func TestDrainLetsARoleForwardInItsHandlerFinish(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	holderSubject := contracts.LegacyAgentSubject("drain-holder")

	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	forwards := make(chan error, 2)
	started := make(chan struct{}, 2)
	if _, err := client.SubscribeCore("notifications.role.drain-test", func(message *natsgo.Msg) {
		started <- struct{}{}
		if err := testwait.InHelper("bus", "Drain to drain the role subscription", message.Sub.IsDraining); err != nil {
			forwards <- err
			return
		}
		forward, err := client.StartRequestStoredTo(holderSubject, contracts.Envelope{
			EventID:       "evt-" + string(message.Data),
			Source:        "agent",
			SourceEventID: "source-" + string(message.Data),
			Topic:         "notifications.role.drain-test",
			DedupeKey:     "drain-" + string(message.Data),
			IssuedAt:      contracts.NowMillis(),
		}, bus.ForwardMsgID("drain-"+string(message.Data), holderSubject), testwait.UntilGiveUp(t), bus.Keep{})
		if err != nil {
			forwards <- err
			return
		}
		_, err = forward.Wait()
		forwards <- err
	}, "drain-test"); err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush role subscription: %v", err)
	}
	for _, body := range []string{"first", "second"} {
		if err := publisher.Publish("notifications.role.drain-test", []byte(body)); err != nil {
			t.Fatalf("publish %s: %v", body, err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush publishes: %v", err)
	}
	testwait.Receive(t, "the first role message to reach its handler", started)

	testwait.Returns(t, "Drain to return once both forwards ended", func() { err = client.Drain(5 * time.Second) })
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	for index := range 2 {
		select {
		case err := <-forwards:
			if err != nil {
				t.Fatalf("forward %d failed during the drain: %v", index+1, err)
			}
		default:
			t.Fatalf("Drain returned with forward %d not finished", index+1)
		}
	}
}

func TestAPublishAfterDrainDoesNotReconnect(t *testing.T) {
	t.Parallel()
	client, release, _ := connectWithHandler(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
	release()
	var err error
	testwait.Returns(t, "Drain to return once the connection drained", func() { err = client.Drain(5 * time.Second) })
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	testwait.Returns(t, "the publish after Drain to return", func() {
		err = client.Publish(contracts.Envelope{
			EventID:       "evt-after-drain",
			Source:        "agent",
			SourceEventID: "source-after-drain",
			Topic:         "notifications.role.after-drain",
			DedupeKey:     "after-drain",
			IssuedAt:      contracts.NowMillis(),
		})
	})
	if err == nil {
		t.Fatal("a publish after Drain succeeded")
	}
	if client.Connected() {
		t.Fatal("a publish after Drain reconnected the client")
	}
}

func TestDrainClosesAtItsDeadlineWhileADeliverySubscriptionDrains(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	start := time.Now()
	fake := bus.MovedAtTheGiveUp(t, clocktest.New(start))
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(fake))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	release := make(chan struct{})
	releaseHandler := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHandler)
	started := make(chan struct{}, 1)
	if _, err := client.SubscribeCore("notifications.role.drain-deadline", func(*natsgo.Msg) {
		started <- struct{}{}
		<-release
	}, "drain-deadline"); err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	if err := client.Conn.Publish("notifications.role.drain-deadline", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	const timeout = 300 * time.Millisecond
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	err = bus.EndsOnlyAt(t, fake, start.Add(timeout-timeout*3/10), "the deliveries' share of the drain", drained)
	releaseHandler()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain error = %v, want deadline exceeded", err)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned at its deadline with the connection still open")
	}
}

func TestDrainWhileReconnectingClosesAtOnce(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	sub, err := client.SubscribeCore("notifications.role.drain-reconnecting", func(*natsgo.Msg) {}, "drain-reconnecting")
	if err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	draining := sub.StatusChanged(natsgo.SubscriptionDraining)
	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })

	testwait.Returns(t, "Drain to close the reconnecting connection", func() { err = client.Drain(5 * time.Second) })
	if !errors.Is(err, natsgo.ErrConnectionReconnecting) {
		t.Fatalf("Drain while reconnecting = %v, want %v", err, natsgo.ErrConnectionReconnecting)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned with the reconnecting connection still open")
	}
	select {
	case _, began := <-draining:
		if began {
			t.Fatal("Drain drained the role subscription of a reconnecting connection rather than closing it at once")
		}
	default:
	}
}

func TestADrainWhileReconnectingRunsItsHooksOnAnEndedContext(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ran := make(chan error, 1)
	client.AddDrainHook(func(ctx context.Context) {
		select {
		case <-ctx.Done():
			ran <- context.Cause(ctx)
		default:
			ran <- errors.New("the hook's context was still live")
		}
	})
	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })

	testwait.Returns(t, "Drain to close the reconnecting connection", func() { err = client.Drain(5 * time.Second) })
	if !errors.Is(err, natsgo.ErrConnectionReconnecting) {
		t.Fatalf("Drain while reconnecting = %v, want %v", err, natsgo.ErrConnectionReconnecting)
	}
	select {
	case cause := <-ran:
		if !errors.Is(cause, bus.ErrConnectionLost) {
			t.Fatalf("the hook ran with %v, want a context ended with %v", cause, bus.ErrConnectionLost)
		}
	default:
		t.Fatal("Drain ran no hook on a connection that was reconnecting")
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned with the reconnecting connection still open")
	}
}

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

func TestDrainKeepsAConnectionThatReconnectedBeforeIt(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.Answered(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	conn := client.Conn
	release := make(chan struct{})
	releaseCallbacks := sync.OnceFunc(func() { close(release) })
	defer releaseCallbacks()
	conn.SetDisconnectErrHandler(func(*natsgo.Conn, error) { <-release })
	onReconnect := conn.ReconnectHandler()
	reconnectRan := make(chan struct{})
	conn.SetReconnectHandler(func(nc *natsgo.Conn) {
		onReconnect(nc)
		close(reconnectRan)
	})

	inHandler := make(chan struct{})
	finish := make(chan struct{})
	finishHandler := sync.OnceFunc(func() { close(finish) })
	defer finishHandler()
	finished := &atomic.Bool{}
	if _, err := conn.Subscribe("drain.reconnected-before", func(*natsgo.Msg) {
		close(inHandler)
		<-finish
		finished.Store(true)
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := conn.Publish("drain.reconnected-before", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", inHandler)

	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	waitFor(t, "the connection to reconnect in place", func() bool {
		return conn.Status() == natsgo.CONNECTED && conn.Stats().Reconnects == 1
	})
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(5 * time.Second) }()
	waitFor(t, "Drain to drain the connection", func() bool {
		failIfReturned(t, "Drain", "it drained the connection", drained)
		return conn.IsDraining()
	})

	closed := conn.StatusChanged(natsgo.CLOSED)
	defer conn.RemoveStatusListener(closed)
	releaseCallbacks()
	testwait.Receive(t, "the reconnect callback to run", reconnectRan)
	waitFor(t, "the client to work through the late reconnect", client.ReconnectWorkDone)
	select {
	case <-closed:
		t.Fatal("the late reconnect callback closed the connection with the delivery still in its handler")
	default:
	}
	finishHandler()
	if err := testwait.Receive(t, "Drain to return once the delivery finished", drained); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if !finished.Load() {
		t.Fatal("Drain returned before the delivery in its handler finished")
	}
	if !conn.IsClosed() {
		t.Fatal("Drain returned with the connection still open")
	}
}

func TestDrainEndsWhenTheConnectionClosesWhileNATSDrainsIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	for attempt := 1; attempt <= 10; attempt++ {
		client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		conn := client.Conn
		inHandler := make(chan struct{})
		release := make(chan struct{})
		releaseHandler := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseHandler)
		if _, err := conn.Subscribe("drain.closed-while-draining", func(*natsgo.Msg) {
			close(inHandler)
			<-release
		}); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		if err := conn.Publish("drain.closed-while-draining", nil); err != nil {
			t.Fatalf("publish: %v", err)
		}
		testwait.Receive(t, "the delivery to reach its handler", inHandler)
		drained := make(chan error, 1)
		go func() { drained <- client.Drain(5 * time.Second) }()
		waitFor(t, "Drain to drain the connection", func() bool {
			failIfReturned(t, "Drain", "it drained the connection", drained)
			return conn.IsDraining()
		})
		conn.Close()
		releaseHandler()
		if err := testwait.Receive(t, "Drain to return once the connection closed while nats.go drained it", drained); err != nil {
			t.Fatalf("attempt %d: drain: %v", attempt, err)
		}
	}
}
