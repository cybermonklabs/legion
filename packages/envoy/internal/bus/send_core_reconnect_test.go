package bus

import (
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestSendCoreGivesNoVerdictForASendAReconnectOvertook(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "send-core-reconnect"
	)
	seed, public := testnats.User(t)
	refusing := testnats.SubscribeGrantConfig(public, "_INBOX.>")
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, refusing, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := Connect([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := client.SubscribeCore(subject, func(*nats.Msg) {}, queue); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn := client.Conn
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	server.Stop(t)
	testwait.Until(t, "the connection to read the stop", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.RECONNECTING
	})
	thaw := server.Freeze(t)
	t.Cleanup(thaw)
	server.Restart(t, granting)
	stale := conn.LastError()
	if conn.Status() != nats.RECONNECTING {
		t.Fatalf("the connection reads %v before the send; the test proves nothing", conn.Status())
	}
	reconnects := conn.Stats().Reconnects

	type answer struct {
		sub      *nats.Subscription
		accepted bool
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		sub, accepted, err := client.sendCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: func(*nats.Msg) {}}, conn, client.js, reconnects)
		answered <- answer{sub, accepted, err}
	}()
	var got answer
	pinged, done := false, false
	testwait.UntilPolling(t, time.Millisecond, "the flush's PING in the reconnect buffer, or the send's answer (the last read is how many bytes nats.go buffered)", func() (int, bool) {
		select {
		case got = <-answered:
			done = true
			return 0, true
		default:
		}
		buffered, err := conn.Buffered()
		pinged = err == nil && buffered > 0
		return buffered, pinged
	})
	if pinged && conn.Status() != nats.RECONNECTING {
		t.Fatalf("the connection reads %v once the PING is buffered; the test proves nothing", conn.Status())
	}
	thaw()
	if !done {
		got = testwait.Receive(t, "sendCore to answer", answered)
	}
	testwait.Until(t, "the connection to reconnect", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
	})
	if errors.Is(got.err, nats.ErrTimeout) {
		t.Fatalf("the flush timed out, so no answer was read; the test proves nothing: %v", got.err)
	}

	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the reconnected connection: %v", err)
	}
	trace := server.Log()
	trace = trace[strings.LastIndex(trace, "Starting nats-server"):]
	if sent := strings.Count(trace, "<<- [SUB "+subject+" "+queue+" "); sent == 0 {
		t.Fatalf("the restarted server received no subscription to %s in %s; the test proves nothing", subject, queue)
	}
	if refused := strings.Count(trace, "Permissions Violation for Subscription"); refused != 0 {
		t.Fatalf("the restarted server refused %d subscriptions; the test proves nothing", refused)
	}

	if got.err == nil {
		_ = got.sub.Unsubscribe()
		t.Fatalf("sendCore answered accepted=%v for a send its connection's reconnect overtook (last error %v as the send began, %v after it); want an error and no verdict", got.accepted, stale, conn.LastError())
	}
	if got.sub != nil {
		t.Fatalf("sendCore returned a subscription beside its error %v", got.err)
	}
}

// If this test fails because it is brittle, delete it.
func TestSendCoreGivesNoVerdictAndDrainsASendItsConnectionReconnectedUnder(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "send-core-reconnected"
		topic   = "notifications.team.send-core-reconnected"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	var conn *nats.Conn
	hooked := false
	client, err := Connect([]string{uri}, answered(t, WithBeforeCoreSendFlush(func() {
		hooked = true
		reconnects := conn.Stats().Reconnects
		server.Restart(t, granting)
		testwait.Until(t, "the connection to reconnect inside the send", func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
		})
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the reconnected connection: %v", err)
		}
		publisher, err := Dial("send-core-publisher", []string{uri}, os.LookupEnv, startDeadline(t))
		if err != nil {
			t.Fatalf("connect the publisher: %v", err)
		}
		defer publisher.Close()
		for range 2 {
			if err := publisher.Publish(topic, []byte("{}")); err != nil {
				t.Fatalf("publish %s: %v", topic, err)
			}
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the publishes: %v", err)
		}
	}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn = client.Conn
	release := make(chan struct{})
	var free sync.Once
	let := func() { free.Do(func() { close(release) }) }
	t.Cleanup(let)
	handled := make(chan string, 2)
	handler := func(msg *nats.Msg) {
		<-release
		handled <- msg.Subject
	}

	start := conn.Stats().Reconnects
	sub, accepted, err := client.sendCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler}, conn, client.js, start)
	if !hooked {
		t.Fatal("the hook before the flush never ran; the test proves nothing")
	}
	if errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the flush timed out, so no answer was read; the test proves nothing: %v", err)
	}
	trace := server.Log()
	trace = trace[strings.LastIndex(trace, "Starting nats-server"):]
	if delivered := strings.Count(trace, "->> [MSG "+topic+" "); delivered != 2 {
		t.Fatalf("the restarted server delivered %d messages on %s, want 2; the test proves nothing", delivered, topic)
	}
	if !errors.Is(err, errSendSuperseded) || sub != nil {
		if sub != nil {
			_ = sub.Unsubscribe()
		}
		t.Fatalf("sendCore answered accepted=%v, error %v, for a send its connection reconnected under; want errSendSuperseded and no subscription", accepted, err)
	}
	let()
	for _, which := range []string{"first", "second"} {
		if got := testwait.Receive(t, "the "+which+" of the 2 messages the new server delivered to the subscription the send made to reach the handler", handled); got != topic {
			t.Fatalf("the handler was handed %s, want %s", got, topic)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleasedAttemptIsNotSentAgainByAReconnectDuringItsDrain(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "send-core-drain-reconnect"
		topic   = "notifications.team.send-core-drain-reconnect"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	var conn *nats.Conn
	restartAndReconnect := func(what string) {
		reconnects := conn.Stats().Reconnects
		server.Restart(t, granting)
		testwait.Until(t, what, func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
		})
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the reconnected connection: %v", err)
		}
	}
	client, err := Connect([]string{uri}, answered(t, WithBeforeCoreSendFlush(func() {
		restartAndReconnect("the connection to reconnect inside the send")
		publisher, err := Dial("send-core-publisher", []string{uri}, os.LookupEnv, startDeadline(t))
		if err != nil {
			t.Fatalf("connect the publisher: %v", err)
		}
		defer publisher.Close()
		for range 2 {
			if err := publisher.Publish(topic, []byte("{}")); err != nil {
				t.Fatalf("publish %s: %v", topic, err)
			}
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the publishes: %v", err)
		}
	}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn = client.Conn
	release := make(chan struct{})
	var free sync.Once
	let := func() { free.Do(func() { close(release) }) }
	t.Cleanup(let)
	entered := make(chan struct{}, 2)
	handler := func(*nats.Msg) {
		entered <- struct{}{}
		<-release
	}

	start := conn.Stats().Reconnects
	sub, _, err := client.sendCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler}, conn, client.js, start)
	if !errors.Is(err, errSendSuperseded) || sub != nil {
		t.Fatalf("sendCore answered error %v, subscription %v; want errSendSuperseded and no subscription, the drain this test needs", err, sub)
	}
	testwait.Receive(t, "the handler to be handed a message, without which the drain has nothing pending and the test proves nothing", entered)

	restartAndReconnect("the connection to reconnect during the drain")
	trace := server.Log()
	trace = trace[strings.LastIndex(trace, "Starting nats-server"):]
	if resent := strings.Count(trace, "<<- [SUB "+subject+" "+queue+" "); resent != 0 {
		t.Fatalf("the server restarted during the drain received the drained attempt's subscription %d times; it holds a queue-group member the client no longer reads", resent)
	}
}

// If this test fails because it is brittle, delete it.
func TestALateReconnectCallbackDoesNotCutAReleasedAttemptsDrain(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "send-core-late-callback"
		topic   = "notifications.team.send-core-late-callback"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	var conn *nats.Conn
	client, err := Connect([]string{uri}, answered(t, WithBeforeCoreSendFlush(func() {
		reconnects := conn.Stats().Reconnects
		server.Restart(t, granting)
		testwait.Until(t, "the connection to reconnect inside the send", func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
		})
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the reconnected connection: %v", err)
		}
		publisher, err := Dial("send-core-publisher", []string{uri}, os.LookupEnv, startDeadline(t))
		if err != nil {
			t.Fatalf("connect the publisher: %v", err)
		}
		defer publisher.Close()
		for range 2 {
			if err := publisher.Publish(topic, []byte("{}")); err != nil {
				t.Fatalf("publish %s: %v", topic, err)
			}
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the publishes: %v", err)
		}
	}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn = client.Conn
	held := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(held) })
	t.Cleanup(unhold)
	holdEnds := testwait.Context(t)
	client.AddDisconnectHook(func() {
		select {
		case <-held:
		case <-holdEnds.Done():
		}
	})
	var callbackBegan atomic.Bool
	callbackRan := make(chan struct{})
	ran := sync.OnceFunc(func() { close(callbackRan) })
	onReconnect := conn.ReconnectHandler()
	conn.SetReconnectHandler(func(nc *nats.Conn) {
		callbackBegan.Store(true)
		onReconnect(nc)
		ran()
	})
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	handled := make(chan string, 2)
	handler := func(msg *nats.Msg) {
		<-release
		handled <- msg.Subject
	}

	start := conn.Stats().Reconnects
	sub, _, err := client.sendCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler}, conn, client.js, start)
	if callbackBegan.Load() {
		t.Fatal("the reconnect's callback began before sendCore returned; the drain did not begin before it and the test proves nothing")
	}
	trace := server.Log()
	trace = trace[strings.LastIndex(trace, "Starting nats-server"):]
	if delivered := strings.Count(trace, "->> [MSG "+topic+" "); delivered != 2 {
		t.Fatalf("the restarted server delivered %d messages on %s, want 2; the test proves nothing", delivered, topic)
	}
	if !errors.Is(err, errSendSuperseded) || sub != nil {
		t.Fatalf("sendCore answered error %v, subscription %v; want errSendSuperseded and no subscription, the drain this test needs", err, sub)
	}
	unhold()
	testwait.Receive(t, "the reconnect's callback to run, without which the test proves nothing", callbackRan)
	testwait.Span(t, 200*time.Millisecond, "the deliveries are sure to catch a wrong cut of the released attempt's drain only before the handler's release; no state, bubble wait or later event shows that the watch completed its keep decision, since after it takes its next event channel the keep writes and sends nothing and the test talks to a NATS server over sockets")
	let()
	for _, which := range []string{"first", "second"} {
		if got := testwait.Receive(t, "the "+which+" of the 2 messages the new server delivered to the attempt to reach the handler (a drain the late callback of the reconnect it began after ended hands it none)", handled); got != topic {
			t.Fatalf("the handler was handed %s, want %s", got, topic)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSendCoreGivesNoVerdictForAnAnswerReadAfterItsConnectionDropped(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "send-core-dropped"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	var conn *nats.Conn
	hooked := false
	client, err := Connect([]string{uri}, answered(t, WithAfterCoreSendFlush(func() {
		hooked = true
		server.Stop(t)
		testwait.Until(t, "the connection to read the stop", func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.RECONNECTING
		})
	}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn = client.Conn

	start := conn.Stats().Reconnects
	sub, accepted, err := client.sendCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: func(*nats.Msg) {}}, conn, client.js, start)
	if !hooked {
		t.Fatal("the hook after the flush never ran; the test proves nothing")
	}
	if reconnects := conn.Stats().Reconnects; reconnects != start {
		t.Fatalf("the connection reconnected %d times inside the send; the test proves nothing about a drop the count does not show", reconnects-start)
	}
	if !errors.Is(err, errSendSuperseded) || sub != nil {
		if sub != nil {
			_ = sub.Unsubscribe()
		}
		t.Fatalf("sendCore answered accepted=%v, error %v, for an answer read after its connection dropped; want errSendSuperseded and no subscription", accepted, err)
	}

	server.Restart(t, granting)
	testwait.Until(t, "the connection to reconnect", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.CONNECTED && conn.Stats().Reconnects > start
	})
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the reconnected connection: %v", err)
	}
	trace := server.Log()
	trace = trace[strings.LastIndex(trace, "Starting nats-server"):]
	if resent := strings.Count(trace, "<<- [SUB "+subject+" "+queue+" "); resent != 0 {
		t.Fatalf("the restarted server received the send's subscription %d times; the client sent again a subscription it gave no verdict on", resent)
	}
}
