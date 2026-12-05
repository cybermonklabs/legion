package bus_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectWithHandler connects a client and subscribes a core handler that signals when a
// delivery reaches it and then holds it for hold.
func connectWithHandler(t *testing.T, hold time.Duration) (*bus.Client, *atomic.Bool) {
	t.Helper()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	started := make(chan struct{})
	finished := &atomic.Bool{}
	if _, err := client.Conn.Subscribe("drain.in-flight", func(*natsgo.Msg) {
		close(started)
		time.Sleep(hold)
		finished.Store(true)
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.Conn.Publish("drain.in-flight", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	return client, finished
}

// A drain lets a delivery already in its handler finish before the connection closes. nats.go's
// Drain only starts the drain, so returning when it returns would close under the handler.
func TestDrainLetsAnInFlightDeliveryFinish(t *testing.T) {
	t.Parallel()
	client, finished := connectWithHandler(t, 300*time.Millisecond)
	if err := client.Drain(5 * time.Second); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if !finished.Load() {
		t.Fatal("Drain returned while a delivery was still in its handler")
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned with the connection still open")
	}
}

// A drain that cannot finish closes the connection at its deadline, so a handler that never
// returns cannot keep a shutting-down process alive.
func TestDrainClosesTheConnectionAtItsDeadline(t *testing.T) {
	t.Parallel()
	client, _ := connectWithHandler(t, 5*time.Second)
	started := time.Now()
	err := client.Drain(200 * time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Drain returned after %s, want about its 200ms deadline", elapsed)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned at its deadline with the connection still open")
	}
}

// The drain's close is a shutdown, not a lost connection: the client does not reconnect and
// re-subscribe afterwards, which would hand deliveries to a process that is about to exit.
func TestDrainDoesNotReconnect(t *testing.T) {
	t.Parallel()
	client, _ := connectWithHandler(t, 0)
	if _, err := client.SubscribeCore("notifications.role.>", func(*natsgo.Msg) {}, "drain-test"); err != nil {
		t.Fatalf("subscribe role lane: %v", err)
	}
	if err := client.Drain(5 * time.Second); err != nil {
		t.Fatalf("drain: %v", err)
	}
	time.Sleep(2 * time.Second)
	if client.Connected() {
		t.Fatal("the client reconnected after Drain closed its connection")
	}
}

// A drain lets a role-lane delivery finish its forward. The listener's role handler forwards each
// message to the holder with StartRequestStoredTo, which opens a reply subscription per forward;
// a connection that is already draining refuses new subscriptions, so the delivery subscriptions
// drain first, while the connection still accepts them. Each handler sleeps before it forwards,
// so both forwards are published after the drain has begun; both are stored on the holder's agent
// subject, which the stream captures and acknowledges as a forward needs.
func TestDrainLetsARoleForwardInItsHandlerFinish(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	holderSubject := contracts.LegacyAgentSubject("drain-holder")

	client, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	forwards := make(chan error, 2)
	started := make(chan struct{}, 2)
	if _, err := client.SubscribeCore("notifications.role.drain-test", func(message *natsgo.Msg) {
		started <- struct{}{}
		time.Sleep(150 * time.Millisecond)
		forward, err := client.StartRequestStoredTo(holderSubject, contracts.Envelope{
			EventID:       "evt-" + string(message.Data),
			Source:        "agent",
			SourceEventID: "source-" + string(message.Data),
			Topic:         "notifications.role.drain-test",
			DedupeKey:     "drain-" + string(message.Data),
			IssuedAt:      contracts.NowMillis(),
		}, bus.ForwardMsgID("drain-"+string(message.Data), holderSubject), 2*time.Second, bus.Keep{})
		if err != nil {
			forwards <- err
			return
		}
		_, err = forward.Wait()
		forwards <- err
	}, "drain-test"); err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush role subscription: %v", err)
	}
	for _, body := range []string{"first", "second"} {
		if err := publisher.Publish("notifications.role.drain-test", []byte(body)); err != nil {
			t.Fatalf("publish %s: %v", body, err)
		}
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush publishes: %v", err)
	}
	testwait.Receive(t, "the first role message to reach its handler", started)

	if err := client.Drain(5 * time.Second); err != nil {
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

// After a drain the client stays down: a publish from a request still in flight at shutdown gets
// an error rather than dialling a new connection nothing will drain.
func TestAPublishAfterDrainDoesNotReconnect(t *testing.T) {
	t.Parallel()
	client, _ := connectWithHandler(t, 0)
	if err := client.Drain(5 * time.Second); err != nil {
		t.Fatalf("drain: %v", err)
	}
	err := client.Publish(contracts.Envelope{
		EventID:       "evt-after-drain",
		Source:        "agent",
		SourceEventID: "source-after-drain",
		Topic:         "notifications.role.after-drain",
		DedupeKey:     "after-drain",
		IssuedAt:      contracts.NowMillis(),
	})
	if err == nil {
		t.Fatal("a publish after Drain succeeded")
	}
	if client.Connected() {
		t.Fatal("a publish after Drain reconnected the client")
	}
}

// A delivery subscription whose handler outlasts the deadline does not hold the drain: Drain waits
// for the subscriptions it drains only until the deadline, then closes the connection.
func TestDrainClosesAtItsDeadlineWhileADeliverySubscriptionDrains(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	started := make(chan struct{}, 1)
	if _, err := client.SubscribeCore("notifications.role.drain-deadline", func(*natsgo.Msg) {
		started <- struct{}{}
		time.Sleep(10 * time.Second)
	}, "drain-deadline"); err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	if err := client.Conn.Publish("notifications.role.drain-deadline", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	began := time.Now()
	err = client.Drain(300 * time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(began); elapsed > 2*time.Second {
		t.Fatalf("Drain returned after %s, want about its 300ms deadline", elapsed)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned at its deadline with the connection still open")
	}
}

// A drain that starts while the connection is reconnecting closes it at once: nothing sent while
// reconnecting reaches the server, so a drained subscription would keep its server-side SUB (a
// reconnect re-sends it) and the drain would only run out its deadline.
func TestDrainWhileReconnectingClosesAtOnce(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := client.SubscribeCore("notifications.role.drain-reconnecting", func(*natsgo.Msg) {}, "drain-reconnecting"); err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })

	began := time.Now()
	_ = client.Drain(5 * time.Second)
	if elapsed := time.Since(began); elapsed > time.Second {
		t.Fatalf("Drain took %s while reconnecting, want it to close at once", elapsed)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("Drain returned with the reconnecting connection still open")
	}
}

// A drain that starts while the connection is reconnecting still runs its hooks, before it closes
// the connection, on a context that has already ended with ErrConnectionLost: each hook then ends
// what it holds and says what it left to the server (kvwatch.Watcher.End), where a drain that ran
// none left the listener's KV watchers unended and said nothing of them.
func TestADrainWhileReconnectingRunsItsHooksOnAnEndedContext(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri})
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

	if err := client.Drain(5 * time.Second); !errors.Is(err, natsgo.ErrConnectionReconnecting) {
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

// Drain does not wait for a bind in flight. A reconnect can lose a bind's request, which JetStream
// then waits out for 10 s, so a shutdown that lands meanwhile, with the listener's 10 s drain
// budget, would spend it on a subscription that delivers nothing yet. Drain returns once the
// connection has drained, and the close ends the bind, which binds nothing.
func TestDrainDoesNotWaitForABindInFlight(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{proxy.url()})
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
		_, err := client.Subscribe("", func(msg *natsgo.Msg) { _ = msg.Ack() }, natsgo.Bind(bus.Stream, consumer), natsgo.ManualAck())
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

	began := time.Now()
	err = client.Drain(5 * time.Second)
	if elapsed := time.Since(began); elapsed > 2*time.Second {
		t.Fatalf("Drain took %s with a bind in flight (%v); want it not to wait for the bind", elapsed, err)
	}
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	// The bound under test, not a wait: the close ends the bind at once, where a bind left to
	// itself waits out JetStream's 10 s for the lost lookup, so 2 s tells the two apart.
	select {
	case err := <-bound:
		if err == nil {
			t.Fatal("the bind in flight at the drain bound the durable")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the bind was still in flight 2s after Drain closed the connection")
	}
	if client.SubOK() {
		t.Fatal("SubOK reports the durable bound after the drain")
	}
}

// A reconnect that came before Drain leaves the connection to the drain, even when nats.go runs its
// callback only once the drain is under way, as a loaded process can: the drain still lets a
// delivery in its handler finish, and returns once the connection has drained. Closing the
// connection there would end Drain at once on the CLOSED event and cut the delivery off.
func TestDrainKeepsAConnectionThatReconnectedBeforeIt(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	conn := client.Conn
	// nats.go runs a connection's callbacks one at a time, in order, so a disconnect callback that
	// waits holds back the reconnect callback queued behind it.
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

	// nats.go's close() sends the CLOSED event synchronously, so a callback that closed the
	// connection has sent it by the time the callback returns.
	closed := conn.StatusChanged(natsgo.CLOSED)
	defer conn.RemoveStatusListener(closed)
	releaseCallbacks()
	testwait.Receive(t, "the reconnect callback to run", reconnectRan)
	// The work of that reconnect runs on a goroutine of the client's, not on nats.go's callback
	// goroutine (bus.Client's queueReconnect), so the row waits for it before it reads what that
	// work left the connection.
	waitFor(t, "the client to work through the late reconnect", client.ReconnectWorkDone)
	select {
	case <-closed:
		t.Fatal("the late reconnect callback closed the connection with the delivery still in its handler")
	default:
	}
	finishHandler()
	// Drain returns an error once its own 5 s deadline passes, so a Drain that waited it out fails
	// here too.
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

// A connection closed while nats.go drains it, as nats.go closes a connection whose server goes
// away during the drain, ends the drain at once. nats.go v1.55.0 keeps the connection closed rather
// than returning it to a draining state, so the CLOSED-event wait returns without a stale-state
// poll. bus.Connect makes no JetStream request (it ensures no stream, unlike ConnectOwningStream),
// so nats.go has no request subscription to drain. The test repeats the close/drain overlap and
// requires each drain to return with a closed connection.
func TestDrainEndsWhenTheConnectionClosesWhileNATSDrainsIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	for attempt := 1; attempt <= 10; attempt++ {
		client, err := bus.Connect([]string{uri})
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
		// The delivery in its handler holds nats.go's drain of the connection's subscriptions.
		waitFor(t, "Drain to drain the connection", func() bool {
			failIfReturned(t, "Drain", "it drained the connection", drained)
			return conn.IsDraining()
		})
		conn.Close()
		releaseHandler()
		// The bound under test, not a wait: a close while nats.go drains ends the drain at once
		// (above), and 1 s tells that from a drain still waiting on a state the close left stale.
		select {
		case err := <-drained:
			if err != nil {
				t.Fatalf("attempt %d: drain: %v", attempt, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("attempt %d: Drain had not returned 1s after the connection closed while nats.go drained it, want at once", attempt)
		}
	}
}
