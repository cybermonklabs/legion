package bus

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A send of the core subscription begun while its connection reconnects gives no verdict. sendCore
// compares the connection's last error before the bind with the one after the flush, and nats.go
// sets that error anew within a reconnect: nil as the reconnect begins (doReconnect), nil after
// each failed attempt, and the handshake's result once an attempt connects (processConnectInit). A
// verdict made across that compares two sessions: a refusal before and nil after counted a
// subscription the new server accepted as refused, and ResendRefusedCore then tried the machine's
// group and dropped the subscription the client held.
//
// Here the server stops and the client starts to reconnect. The relay then freezes and the server
// starts again, granting the subscription: an attempt can connect to the relay but its handshake
// cannot finish. sendCore runs now. Without a check of the session as the send begins, nats.go kept
// the subscription for the reconnect and put the flush's PING in its reconnect buffer; the relay
// thaws once that PING is buffered, the reconnect finishes, the server accepts the subscription,
// and the PING's PONG ends the flush. sendCore must answer with an error, not a verdict made across
// the two sessions. The client redials shortReconnectWait apart (WithReconnectWait), so it
// reconnects as soon as the relay thaws and nats.go dials it, and the row waits for that reconnect,
// reading no duration.
//
// The two tests after this one place a change of session inside a send that began on a connected
// connection, with the hooks around sendCore's flush.
func TestSendCoreGivesNoVerdictForASendAReconnectOvertook(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "send-core-reconnect"
	)
	seed, public := testnats.User(t)
	refusing := testnats.SubscribeGrantConfig(public, "_INBOX.>")
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, refusing, []string{"-DV", "-js"}, false)
	client, err := Connect([]string{uri}, WithEnvironment(testnats.SeedOnly(seed)), WithReconnectWait(shortReconnectWait))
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
	// The PING is the one thing a reconnecting connection buffers here: the bind's SUB waits for
	// the reconnect, which sends every subscription again. A send that ended before it bound
	// anything buffers nothing, so the wait also ends when the answer arrives.
	var got answer
	pinged, done := false, false
	testwait.Until(t, "the flush's PING in the reconnect buffer, or the send's answer (the last read is how many bytes nats.go buffered)", func() (int, bool) {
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

	// The restarted server accepted every subscription it was sent. nats.go reads CONNECTED before
	// it sends the subscriptions again, under the connection's lock, so this flush's PING follows
	// them and its PONG comes once the server has read, and traced, every one.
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

// A send whose connection reconnects between the bind and the server's answer gives no verdict,
// and the subscription it made is drained, not unsubscribed. nats.go sends that subscription again
// with every other one as it reconnects, so the new server may accept it and deliver to it; the
// answer the flush then reads is the new session's, and the last error was cleared on the way.
//
// The hook before the flush restarts the server, which grants the subscription, waits for the
// client to reconnect and for the server to hold the subscription nats.go sent again, and has two
// messages published to it. The handler holds the first, and the second waits behind it. sendCore
// must end with errSendSuperseded and leave both messages to the handler: an unsubscribe would drop
// the second. The client redials shortReconnectWait apart (WithReconnectWait), so the hook waits
// for the reconnect only as long as nats.go takes, and no verdict reads how long that took.
func TestSendCoreGivesNoVerdictAndDrainsASendItsConnectionReconnectedUnder(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "send-core-reconnected"
		topic   = "notifications.team.send-core-reconnected"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	environment := testnats.SeedOnly(seed)
	var conn *nats.Conn
	hooked := false
	client, err := Connect([]string{uri}, WithEnvironment(environment), WithReconnectWait(shortReconnectWait), WithBeforeCoreSendFlush(func() {
		hooked = true
		reconnects := conn.Stats().Reconnects
		server.Restart(t, granting)
		testwait.Until(t, "the connection to reconnect inside the send", func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
		})
		// nats.go reads CONNECTED before it sends the subscriptions again, under the connection's
		// lock, so this flush's PONG comes once the server holds the subscription it was sent.
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the reconnected connection: %v", err)
		}
		publisher, err := Dial("send-core-publisher", []string{uri}, environment)
		if err != nil {
			t.Fatalf("connect the publisher: %v", err)
		}
		defer publisher.Close()
		for range 2 {
			if err := publisher.Publish(topic, []byte("{}")); err != nil {
				t.Fatalf("publish %s: %v", topic, err)
			}
		}
		// The server delivers each message as it reads it, so both are on their way to the client
		// before this flush's PONG, and so before the PONG of the send's own flush.
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the publishes: %v", err)
		}
	}))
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

// A drained attempt is not sent again by a reconnect during its drain. nats.go keeps a draining
// subscription in its set until the handler has taken what it holds, so a reconnect in that time
// sends it again, and checkDrained then removes it with no UNSUB ever written: the server would
// hold a member of the attempt's queue group that the client no longer reads. The drain is watched
// (watchDrain), so the reconnect finds it unsubscribed.
//
// As in the test above, a restart inside the send leaves the attempt with two messages, the
// handler holding the first, and sendCore drains it. While the handler still holds it, the server
// restarts again. Once the client has reconnected, the server must hold no subscription in the
// attempt's queue group. The client redials shortReconnectWait apart (WithReconnectWait), so each
// restart's reconnect is waited for only as long as nats.go takes, and no verdict reads how long
// that took.
func TestAReleasedAttemptIsNotSentAgainByAReconnectDuringItsDrain(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "send-core-drain-reconnect"
		topic   = "notifications.team.send-core-drain-reconnect"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	environment := testnats.SeedOnly(seed)
	var conn *nats.Conn
	restartAndReconnect := func(what string) {
		reconnects := conn.Stats().Reconnects
		server.Restart(t, granting)
		testwait.Until(t, what, func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
		})
		// nats.go reads CONNECTED before it sends the subscriptions again, under the connection's
		// lock, so this flush's PONG comes once the server holds every subscription it was sent.
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the reconnected connection: %v", err)
		}
	}
	client, err := Connect([]string{uri}, WithEnvironment(environment), WithReconnectWait(shortReconnectWait), WithBeforeCoreSendFlush(func() {
		restartAndReconnect("the connection to reconnect inside the send")
		publisher, err := Dial("send-core-publisher", []string{uri}, environment)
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
	}))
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

// drainWatchState reads the watch (watchDrain) that releaseAttempt started, on the goroutine
// numbered starter (goroutinetest.ID), for the drain of a released attempt: the state its trace's
// header names ("goroutine <id> [<state>]:", without how long it has been in it), which is "" once
// no such watch runs. It reads one dump of every goroutine (goroutinetest.Traces) and takes for the
// watch the goroutine that releaseAttempt started on starter, so the watch of another test running
// in parallel is never read. That goroutine is the watch: releaseAttempt starts no other, and one
// that has not begun to run yet names only the wrapper Go starts watchDrain through
// (releaseAttempt.gowrap1). A watch waits on its channels in one select, which the dump names
// "select"; it reads where the watch is, never how long it has been there.
func drainWatchState(starter uint64) string {
	started := fmt.Sprintf("created by github.com/sjawhar/envoy/internal/bus.(*Client).releaseAttempt in goroutine %d\n", starter)
	for _, trace := range goroutinetest.Traces() {
		if !strings.Contains(trace, started) {
			continue
		}
		_, header, _ := strings.Cut(trace, "[")
		state, _, _ := strings.Cut(header, "]")
		state, _, _ = strings.Cut(state, ",")
		return state
	}
	return ""
}

// A released attempt's drain is not cut by the late callback of the reconnect it began after.
// nats.go queues a reconnect's callback (onReconnect, which reports the connection event) under the
// connection's lock, and the PONG of a flush needs that lock too, so the flush can return, sendCore
// release its attempt and the drain begin on the reconnected session before that callback has run.
// The event the callback then reports wakes the drain's watch (watchDrain), whose channel was taken
// before it, but the session it reports is the one the drain began in: an unsubscribe there would
// drop what that session delivered to the attempt.
//
// As in TestSendCoreGivesNoVerdictAndDrainsASendItsConnectionReconnectedUnder, a restart inside the
// send leaves the attempt with two messages, the handler holding the first, and sendCore drains it.
// Here the client's callback goroutine is also held, in a disconnect hook, until sendCore has
// returned, so the reconnect's callback runs after the drain began. Once it has run, the row waits
// for the drain's watch to have taken the event the callback reported: the watch's goroutine
// (drainWatchState) waits in its select again, which it does only on a channel no event has closed
// yet, so only once it has read the session and gone on watching, or it has ended. Then the
// handler is let go and must be handed both messages. A watch that cuts the drain at that event has
// cut it by then, however late the scheduler runs it, so the row fails such a watch every time.
//
// The controls, each of which fails the row as proving nothing: the reconnect's callback had not
// begun when sendCore returned, the restarted server delivered both messages, and the watch was
// running once sendCore had returned. The client redials shortReconnectWait apart
// (WithReconnectWait), so the hook waits for the reconnect only as long as nats.go takes, and no
// verdict reads how long that took.
func TestALateReconnectCallbackDoesNotCutAReleasedAttemptsDrain(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "send-core-late-callback"
		topic   = "notifications.team.send-core-late-callback"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	environment := testnats.SeedOnly(seed)
	var conn *nats.Conn
	client, err := Connect([]string{uri}, WithEnvironment(environment), WithReconnectWait(shortReconnectWait), WithBeforeCoreSendFlush(func() {
		reconnects := conn.Stats().Reconnects
		server.Restart(t, granting)
		testwait.Until(t, "the connection to reconnect inside the send", func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.CONNECTED && conn.Stats().Reconnects > reconnects
		})
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the reconnected connection: %v", err)
		}
		publisher, err := Dial("send-core-publisher", []string{uri}, environment)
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
	}))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn = client.Conn
	// nats.go runs its callbacks on one goroutine, in order, so the reconnect's callback waits
	// behind the restart's disconnect callback, which this hook holds until unhold. It holds for no
	// span of its own, only until unhold or the end of the test's waits (testwait.Context): the
	// restart, the reconnect and the send can take longer on a loaded machine with nothing wrong, and
	// a hook that let go first would let the reconnect's callback begin before sendCore returned.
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

	// sendCore runs on this goroutine, so the watch of the drain it releases its attempt to is a
	// goroutine this one starts (releaseAttempt).
	sending := goroutinetest.ID()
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
	if drainWatchState(sending) == "" {
		t.Fatal("no watch (watchDrain) of the released attempt's drain runs once sendCore returned; the test proves nothing about a watch the late callback wakes")
	}
	unhold()
	testwait.Receive(t, "the reconnect's callback to run, without which the test proves nothing", callbackRan)
	// The callback reported its event before it returned, so the watch's select, which never
	// waits on a closed channel, waits again only once the watch has taken the next channel and
	// read the session after the event; a watch that unsubscribed has ended.
	testwait.Until(t, `the drain's watch to have taken the event the reconnect's callback reported, waiting in its select again or ended (the reading is its goroutine's state, "" once it ended)`, func() (string, bool) {
		state := drainWatchState(sending)
		return state, state == "" || state == "select"
	})
	let()
	for _, which := range []string{"first", "second"} {
		if got := testwait.Receive(t, "the "+which+" of the 2 messages the new server delivered to the attempt to reach the handler (a drain the late callback of the reconnect it began after ended hands it none)", handled); got != topic {
			t.Fatalf("the handler was handed %s, want %s", got, topic)
		}
	}
}

// A send whose connection drops after the server's answer arrived, and before it is read, gives no
// verdict. nats.go turns the connection RECONNECTING and then clears its last error, and it counts
// the reconnect only once a dial succeeds, so with the server gone the count has not moved: the
// status is what shows the answer's session has ended. The subscription the send made is
// unsubscribed, not drained: a draining subscription stays in nats.go's set, and the reconnect would
// send it again with no UNSUB, a member of the queue group that the client no longer reads.
//
// The hook after the flush stops the server and waits for the connection to read RECONNECTING.
// sendCore must end with errSendSuperseded. The server then starts again, granting the
// subscription, and once the client has reconnected the server must have received no subscription
// in the send's queue group.
//
// The client waits heldReconnectWait between nats.go's reconnect attempts, which the row never
// waits out: with one server in its pool, nats.go sleeps that wait before its first attempt after
// the drop (doReconnect), so it makes no dial between the server's stop and the control's read that
// no reconnect was counted inside the send. The stopped server's relay accepts and closes each
// dial, and nats.go v1.55.0 counts a reconnect as its dial succeeds, before the handshake, so a
// dial landing there would make the control read a run that proves nothing; the bus's own second
// only made such a dial unlikely, not impossible. Once the server is back, the row forces each next
// attempt itself (Conn.ForceReconnect, which ends the sleep of a connection that is reconnecting)
// until the connection reads connected, and no verdict reads how long that took.
func TestSendCoreGivesNoVerdictForAnAnswerReadAfterItsConnectionDropped(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "send-core-dropped"
	)
	seed, public := testnats.User(t)
	granting := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granting, []string{"-DV", "-js"}, false)
	var conn *nats.Conn
	hooked := false
	client, err := Connect([]string{uri}, WithEnvironment(testnats.SeedOnly(seed)), WithReconnectWait(heldReconnectWait), WithAfterCoreSendFlush(func() {
		hooked = true
		server.Stop(t)
		testwait.Until(t, "the connection to read the stop", func() (nats.Status, bool) {
			status := conn.Status()
			return status, status == nats.RECONNECTING
		})
	}))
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
	testwait.Until(t, "the connection to reconnect, each next attempt forced by the row (the reading is its status)", func() (nats.Status, bool) {
		status := conn.Status()
		if status == nats.RECONNECTING {
			// Ends nats.go's sleep of heldReconnectWait at once; a closed connection refuses it,
			// and the wait then fails naming the status it read.
			_ = conn.ForceReconnect()
		}
		return status, status == nats.CONNECTED && conn.Stats().Reconnects > start
	})
	// nats.go reads CONNECTED before it sends the subscriptions again, so this flush's PONG comes
	// once the server has read every one.
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the reconnected connection: %v", err)
	}
	trace := server.Log()
	trace = trace[strings.LastIndex(trace, "Starting nats-server"):]
	if resent := strings.Count(trace, "<<- [SUB "+subject+" "+queue+" "); resent != 0 {
		t.Fatalf("the restarted server received the send's subscription %d times; the client sent again a subscription it gave no verdict on", resent)
	}
}

// heldReconnectWait is the reconnect wait (WithReconnectWait) of a client whose row must see
// nats.go make no reconnect attempt of its own: an hour, past every test binary's -timeout, so
// nats.go dials again only when the row forces the attempt (Conn.ForceReconnect).
const heldReconnectWait = time.Hour
