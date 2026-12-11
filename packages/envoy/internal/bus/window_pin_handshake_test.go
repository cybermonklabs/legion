package bus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ConnectLettingRetries builds a client with connect (Connect or ConnectOwningStream) and options,
// so that no retry of the constructor after a failed dial waits on a clock of the row's own
// (WithClock). The wait between a connect's tries (connectRetryWait, connectTrying) runs on the
// dial clock (WithDialClock), the real clock unless options set one, so a row's WithClock fake
// holds none of it. ConnectLettingRetries keeps that true should a retry of the constructor be
// armed on the row's own clock: without it, a row whose fake never moves past that retry, or moves
// only after the constructor returns, would never connect after a failed dial on a loaded machine.
//
// When options set no client clock (or leave it at clock.Real), ConnectLettingRetries calls
// connect as it is and returns its answer. Otherwise it wraps the row's clock so that any Sleep
// called while the constructor runs waits on a clocktest.Fake of the helper's own and reports its
// deadline to the helper, which moves its fake there. ConnectLettingRetries runs connect on a
// goroutine of its own, never waits for a retry, returns as soon as connect does, and fails t
// through testwait.Context if connect never returns. retrySleepClock says what becomes of a Sleep
// called after connect has returned and before that goroutine marks the constructor done
// (constructorDone). Everything else stays on the row's own clock: Now, timers, deadline contexts,
// and any Sleep called once the constructor is marked done.
func ConnectLettingRetries(t testing.TB, connect func([]string, ...ConnectOption) (*Client, error), urls []string, options ...ConnectOption) (*Client, error) {
	t.Helper()
	parsed := parseConnectOptions(options)
	if parsed.clock == clock.Real() {
		return connect(urls, options...)
	}
	stopped := make(chan struct{})
	defer close(stopped)
	wrapped := &retrySleepClock{
		Clock:   parsed.clock,
		retries: clocktest.New(time.Time{}),
		armed:   make(chan time.Time),
		stopped: stopped,
	}
	wrappedOptions := append(append([]ConnectOption(nil), options...), WithClock(wrapped))
	type answer struct {
		client *Client
		err    error
	}
	// done is unbuffered, so an answer is delivered only to the loop below. A constructor that
	// returns once the loop has given up finds stopped closed instead, and closes the client it
	// made, which nothing else would close.
	done := make(chan answer)
	go func() {
		client, err := connect(urls, wrappedOptions...)
		wrapped.mu.Lock()
		wrapped.constructorDone = true
		wrapped.mu.Unlock()
		select {
		case done <- answer{client: client, err: err}:
		case <-stopped:
			if client != nil {
				client.Close()
			}
		}
	}()
	ctx := testwait.Context(t)
	for {
		select {
		case got := <-done:
			return got.client, got.err
		case at := <-wrapped.armed:
			wrapped.mu.Lock()
			if at.After(wrapped.retries.Now()) {
				wrapped.retries.Set(at)
			}
			wrapped.mu.Unlock()
		case <-ctx.Done():
			name := runtime.FuncForPC(reflect.ValueOf(connect).Pointer()).Name()
			t.Fatalf("%s did not return before the test's shared wait gave up: %v", name, ctx.Err())
		}
	}
}

// retrySleepClock is the row's clock in every method except that Sleep called while the
// constructor runs waits on retries (a clocktest.Fake of ConnectLettingRetries's own) and tells
// ConnectLettingRetries its deadline on armed. The goroutine that ran connect marks the constructor
// done (constructorDone) only after connect has returned, so a Sleep called in between, on a
// goroutine connect left running, still waits on retries, which ConnectLettingRetries moves until
// it has connect's answer; one whose deadline ConnectLettingRetries has not taken before it returns
// waits its whole span on the row's clock instead (stopped). A Sleep called once the constructor is
// marked done is the row's clock's Sleep. The wait between a connect's tries runs on the dial clock
// (WithDialClock), the real clock unless the options set one, and never on this clock, so a retry
// of the constructor reaches this Sleep only should one be armed on the row's own clock
// (WithClock).
type retrySleepClock struct {
	clock.Clock
	mu              sync.Mutex
	retries         *clocktest.Fake
	armed           chan time.Time
	stopped         <-chan struct{}
	constructorDone bool
}

func (c *retrySleepClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	if c.constructorDone {
		c.mu.Unlock()
		return c.Clock.Sleep(ctx, d)
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
	}
	if d <= 0 {
		c.mu.Unlock()
		return nil
	}
	at := c.retries.Now().Add(d)
	timer := c.retries.NewTimer(d)
	c.mu.Unlock()
	defer timer.Stop()

	select {
	case c.armed <- at:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.stopped:
		return c.Clock.Sleep(ctx, d)
	}
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ownRetryingClient is a client (retryingServerClient) of a server of the row's own, for a row
// that stops its server and passes WithClock.
func ownRetryingClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.Server) {
	t.Helper()
	server, uri := testnats.Start(t)
	return retryingServerClient(t, uri, options...), server
}

// sharedRetryingClient is a client (retryingServerClient) of an account of the row's own on the
// package's shared server (testnats.URL), for a row that passes WithClock and never stops its
// server.
func sharedRetryingClient(t *testing.T, options ...ConnectOption) *Client {
	t.Helper()
	return retryingServerClient(t, testnats.URL(t), options...)
}

// retryingServerClient is a client (Connect through ConnectLettingRetries) of the server at uri,
// named after the row and closed when it ends, with options, whose JetStream requests wait to the
// test's give-up (answered) unless options set a wait of their own.
func retryingServerClient(t *testing.T, uri string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := ConnectLettingRetries(t, Connect, []string{uri}, answered(t, append([]ConnectOption{WithName(t.Name())}, options...)...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

// heldHandshakeClient is a client of its own, owning the stream and connected with options, through
// a handshake hold of its own (testnats.HandshakeHold) on the package's shared server. The hold is
// released and the proxy restored before the client closes, since nats.go's Close waits for its
// connection lock, which a held handshake or a held write holds. Its windows run on the real clock,
// where a first send's wait for a connection ends at publishAcknowledgementTimeout, unless options
// set a window clock. The rows of this file and of conn_lives_check_test.go pass
// WithWindowClock(clocktest.Held()), a fake they never move, so a first send's wait for a connection
// and a Probe's flush are each ended by nothing but the answer the row waits for; they make each
// first send of such a window through firstSend, or on a goroutine of its own whose answer they
// Receive, so a pin that never comes fails the row naming it. It connects through
// ConnectLettingRetries, and its client's JetStream requests wait to the test's give-up (answered)
// unless options set a wait of their own.
func heldHandshakeClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := ConnectLettingRetries(t, ConnectOwningStream, []string{hold.URL()}, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	return client, hold
}

// firstSend makes the first send (pinToSend) of w, a window not yet pinned of a heldHandshakeClient
// given WithWindowClock(clocktest.Held()), inside the shared wait, and returns what it answered.
// That send waits for a connection on the held window clock, which nothing moves, so only a pin
// ends it: made on the test goroutine, a pin loop that never pins would hang the test binary to
// Go's alarm, where here the wait gives up naming what, the pin the row waits for.
func firstSend(t *testing.T, w *window, what string) (err error) {
	t.Helper()
	testwait.Returns(t, what, func() { err = w.pinToSend() })
	return err
}

// goroutineState is the state a goroutine trace's header line names, "goroutine <id> [<state>]:",
// without how long the goroutine has been in it (", 2 minutes").
func goroutineState(trace string) string {
	header, _, _ := strings.Cut(trace, "\n")
	_, state, _ := strings.Cut(header, "[")
	state, _, _ = strings.Cut(state, "]")
	state, _, _ = strings.Cut(state, ",")
	return state
}

// waitsForConnLock reports whether the goroutine numbered id (goroutinetest.ID) waits for nats.go's
// connection lock in traces, one dump of every goroutine (goroutinetest.Traces), with the state its
// trace's header names (goroutineState), which is "" once it has returned. A row takes one dump per
// reading and hands it to each read of that reading, so the goroutines it reads are read at one
// moment. It takes the goroutine for one waiting for that lock when its state is a wait for a sync
// lock and the first frame below the runtime's and the sync package's own is a method of nats.go's
// Conn: a Conn's calls hold no other lock of theirs longer than a read or a write of a map
// (subsMu), so a goroutine that stays there waits for the connection lock (Conn.mu). A row reads it
// to know that a call waits where nothing but the lock's release, the row's own next action, ends
// its wait, since neither the bus nor nats.go counts the callers the lock holds back. It reads where
// the goroutine is, never how long it has been there.
func waitsForConnLock(traces []string, id uint64) (state string, waits bool) {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range traces {
		if !strings.HasPrefix(trace, header) {
			continue
		}
		state = goroutineState(trace)
		switch state {
		case "sync.Mutex.Lock", "sync.RWMutex.Lock", "sync.RWMutex.RLock":
		default:
			return state, false
		}
		for _, frame := range strings.Split(trace, "\n")[1:] {
			if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "runtime.") || strings.HasPrefix(frame, "sync.") || strings.HasPrefix(frame, "internal/sync.") {
				continue
			}
			// The runtime prints the package path's last element with its dots escaped,
			// github.com/nats-io/nats%2ego, so the match is on its start and the method's receiver.
			return state, strings.HasPrefix(frame, "github.com/nats-io/nats") && strings.Contains(frame, ".(*Conn).")
		}
		return state, false
	}
	return "", false
}

// A window's pin is not held across a reconnect's handshake. While the hub holds its answer to the
// client's CONNECT, nats.go holds its connection lock, and a send of a window that read the
// connection under the window's pin held the pin until the handshake attempt ended: the send that
// held it gave no answer, and every other send of the window waited behind it. The row decides by
// events and counts, never by how long a call took:
//   - pinned before the hold: two sends and a Probe of a window pinned before the hold, made at once
//     while a handshake is held, each answer ErrUnavailable within that attempt
//     (HandshakeHold.AnswersWithinAttempt);
//   - first send during the hold: two first sends of a window made during the hold each reach that
//     window's wait for a connection (pinFirst) while neither has answered, so they wait side by side
//     and neither waits behind the other on the pin; once the hold is released, both pin the
//     connection.
//
// The controls: each client pins a window before the hold, and once the hold is released and the
// client has heard of its reconnect, a new window sends twice, so the answers are the hold's and not
// a client that cannot connect. The held attempt ends only when the row ends it
// (HoldReconnectUntilEnded gives the client a connect timeout of the test's own), so no timer of
// nats.go's ends a call the row waits for. The two cases run at once, each on a client and a hold
// of its own. The first case waits, once the attempt is held, for the life the window pinned to end
// (lifeEnded) before it makes the sends and the Probe: connLife's drain ends that life on a
// goroutine of its own as it takes nats.go's report of the drop, and nothing orders that before the
// hold takes the attempt, so a send checked before the drain ran would still find the life current
// and answer nil, and the Probe would flush into the held lock. The negative control is the pin as
// it was (ensureConnWithContext, Stats and current() under pinning): its answers do not come while
// the attempt is held, so the wait for them gives up, and its first sends do not both reach their
// wait for a connection while the handshake is held. A life that does not end at nats.go's report
// fails the first case at the wait for that end, which gives up: the client's life check cannot end
// it either, since its reads wait for the lock the held attempt holds.
func TestAWindowsPinIsNotHeldAcrossAHeldHandshake(t *testing.T) {
	t.Parallel()
	pinsAgain := func(t *testing.T, client *Client, hold *testnats.HandshakeHold) {
		t.Helper()
		heard := heardReconnects(client)
		hold.Release()
		testwait.Receive(t, "control: the client to hear of its reconnect once the hold is released", heard)
		w := client.WindowUntil(nil).(*window)
		if err := firstSend(t, w, "control: a new window's first send to pin the connection once the client heard of its reconnect"); err != nil {
			t.Fatalf("control: send 1 of a new window, once the client heard of its reconnect, answered %v, want nil", err)
		}
		if err := w.pinToSend(); err != nil {
			t.Fatalf("control: send 2 of a new window, once the client heard of its reconnect, answered %v, want nil", err)
		}
	}

	t.Run("pinned before the hold", func(t *testing.T) {
		t.Parallel()
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithReconnectWait(shortReconnectWait))
		w := client.WindowUntil(nil).(*window)
		if err := firstSend(t, w, "control: the window's first send to pin the connection before the hold"); err != nil {
			t.Fatalf("control: the window's first send could not pin the connection before the hold: %v", err)
		}
		hold.HoldReconnectUntilEnded(t, w.conn)
		waitForLifeEnded(t, w.lifeEnded())
		probe := func() error { return w.Probe(time.Second) }
		answers := hold.AnswersWithinAttempt(t, w.conn, "a send or probe of the pinned window", w.pinToSend, w.pinToSend, probe)
		for i, err := range answers {
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("a send or probe of the pinned window %d answered %v while the handshake was held, want ErrUnavailable", i+1, err)
			}
		}
		pinsAgain(t, client, hold)
	})

	t.Run("first send during the hold", func(t *testing.T) {
		t.Parallel()
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithReconnectWait(shortReconnectWait))
		if err := firstSend(t, client.WindowUntil(nil).(*window), "control: a window's first send to pin the connection before the hold"); err != nil {
			t.Fatalf("control: a window could not pin the connection before the hold: %v", err)
		}
		conn := client.Connection()
		hold.HoldReconnectUntilEnded(t, conn)
		w := client.WindowUntil(nil).(*window)
		var waits atomic.Int64
		count := func() { waits.Add(1) }
		w.connectionWaitEntered.Store(&count)
		answers := make(chan error, 2)
		// Each first send waits for a connection on the client's window clock, a fake nothing moves
		// (clocktest.Held), so the minute never passes and only the hold's release ends the
		// wait: a defect run fails on the row's own wait below, on the line that names the cause.
		for range 2 {
			go func() { answers <- w.pin(time.Minute) }()
		}
		testwait.Until(t, "both first sends to reach their wait for a connection (pinFirst) while the handshake is held, so they wait side by side", func() (string, bool) {
			select {
			case err := <-answers:
				t.Fatalf("a first send answered %v before both first sends had reached their wait for a connection: they did not wait side by side", err)
			default:
			}
			n := waits.Load()
			return fmt.Sprintf("%d of two first sends reached it; one still waiting behind the other on the window's pin", n), n >= 2
		})
		select {
		case err := <-answers:
			t.Fatalf("a first send answered %v while the handshake was held, want it still waiting for a connection", err)
		default:
		}
		testnats.RequireLockHeld(t, conn)
		hold.Release()
		for send := range 2 {
			if err := testwait.Receive(t, fmt.Sprintf("first send %d to answer once the hold is released", send+1), answers); err != nil {
				t.Errorf("first send %d answered %v once the hold was released, want nil", send+1, err)
			}
		}
	})
}

// heardReconnects returns a channel that takes a value each time client has heard of a reconnect:
// its reconnect hooks run after it has reported the reconnect (queueReconnect, ConnectionChanged).
func heardReconnects(client *Client) <-chan struct{} {
	heard := make(chan struct{}, 4)
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		select {
		case heard <- struct{}{}:
		default:
		}
		return nil
	})
	return heard
}

// A window pinned after nats.go has reconnected its connection, and before the client has heard of
// that reconnect, keeps its pin once the client hears of it; and a window pinned before the drop
// refuses the reconnected connection before the client has heard of the drop, before it has heard of
// the reconnect, and after. nats.go marks a reconnected connection connected before its callback
// goroutine runs the client's onDisconnect and queueReconnect, and onDisconnect waits for the
// client's lock, which a caller may hold while nats.go's lock keeps it waiting: Drain holds it
// while it reads the connection's reconnect count. So a check that waited for the client to hear of
// an event would let the old window send on the reconnected connection in that gap, and a check that
// took any client event since the pin for a loss would refuse the new window's good connection once
// the client heard.
//
// The row holds both gaps open. It holds the client's lock through the drop and the reconnect, as
// that caller would, so the client has heard of neither; then a disconnect hook, which runs on
// nats.go's callback goroutine ahead of the reconnect's callback, holds the client between hearing of
// the drop and hearing of the reconnect. Every step waits for an event: nats.go reconnected with the
// reconnect counted, the old life ended, the hook entered, the client's reconnect hook run. The old
// life ends when connLife's drain takes nats.go's report of the drop, on a goroutine of its own that
// waits for neither the client's lock nor its callbacks, so the row waits for that end
// (waitForLifeEnded) once nats.go has reconnected and before the old window's first check, while
// the client still has heard of nothing. The client's own clock (WithClock) is a fake that nothing
// moves before the test's give-up (movedAtTheGiveUp), which holds off the life check's period
// (lifeCheckEvery) and every other client timer, so nothing but nats.go's report ends the old life.
//
// The controls: nats.go reads the connection connected, with the reconnect counted, before the
// windows are checked; the client has heard of neither event at the first check, of the drop alone
// at the next, and of the reconnect by the last; and a window pinned after the client heard sends.
// The negative controls: a check that reads nothing of nats.go's until the client has heard of an
// event lets the old window send before the client hears of the drop; a check that takes any client
// event since the pin for a loss refuses the new window once the client heard; a life that does not
// end at nats.go's report fails the row at the wait for that end, which gives up.
func TestAWindowPinnedBeforeTheClientHearsOfAReconnectKeepsIt(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithClock(movedAtTheGiveUp(t, clocktest.Held())), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	before := conn.Stats().Reconnects
	old := client.WindowUntil(nil).(*window)
	if err := firstSend(t, old, "control: the old window's first send to pin the connection before the drop"); err != nil {
		t.Fatalf("control: the old window's first send, before the drop, answered %v, want nil", err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	open := func() { released.Do(func() { close(release) }) }
	t.Cleanup(open)
	client.AddDisconnectHook(func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	})
	heard := heardReconnects(client)

	// The client's lock, held as Drain holds it while it waits for nats.go's lock to read the
	// reconnect count. Let go before the client closes, whose Close takes it.
	client.mu.Lock()
	var unlocked sync.Once
	unlock := func() { unlocked.Do(client.mu.Unlock) }
	t.Cleanup(unlock)
	hold.Cut()
	hold.Restore()
	waitForReconnect(t, conn, before)
	waitForLifeEnded(t, old.lifeEnded())
	select {
	case <-entered:
		t.Fatal("control: the client heard of the drop while the row held its lock, so the first gap was not held")
	default:
	}
	if err := old.pinToSend(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("the old window's send on the reconnected connection, before the client heard of the drop, answered %v, want ErrUnavailable", err)
	}
	unlock()
	testwait.Receive(t, "control: the client's disconnect hook to run once the row lets the client's lock go", entered)
	select {
	case <-heard:
		t.Fatal("control: the client heard of the reconnect while its disconnect hook held nats.go's callbacks, so the second gap was not held")
	default:
	}
	if err := old.pinToSend(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("the old window's send on the reconnected connection, before the client heard of the reconnect, answered %v, want ErrUnavailable", err)
	}
	w := client.WindowUntil(nil).(*window)
	if err := firstSend(t, w, "control: the new window's first send to pin the reconnected connection while the client's disconnect hook holds nats.go's callbacks"); err != nil {
		t.Fatalf("control: the new window's first send, after nats.go had reconnected, answered %v, want nil", err)
	}
	open()
	testwait.Receive(t, "control: the client to hear of the reconnect once the disconnect hook is released", heard)
	if err := w.pinToSend(); err != nil {
		t.Errorf("the new window's next send, once the client heard of the reconnect its pin already counted, answered %v, want nil", err)
	}
	if err := old.pinToSend(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("the old window's send on the reconnected connection, once the client heard of the reconnect, answered %v, want ErrUnavailable", err)
	}
	if err := firstSend(t, client.WindowUntil(nil).(*window), "control: the first send of a window made once the client heard of the reconnect to pin the connection"); err != nil {
		t.Errorf("control: a window pinned once the client heard of the reconnect answered %v, want nil", err)
	}
}

// A window does not take a connection that stays connected for a lost one while a write holds
// nats.go's connection lock: a slow socket holds it for as long as the write takes, and nothing
// about the connection has changed. A send and a Probe of a window pinned before the write answer
// nil once the link moves again, and the send is stored. The Probe is given the outbox's probe
// budget (outbox's probeTimeout, 2 s), as the batch's probe of a connection whose sends failed is,
// on the client's window clock, which the row never moves, so only the lock decides when it answers.
// The send's wait for the stream's acknowledgement (publishAcknowledgementTimeout) runs on an
// acknowledgement clock the row never moves too (WithPublishAcknowledgementClock), so only the
// acknowledgement answers it.
//
// The row makes the send and the Probe, each on a goroutine whose id it notes, and lets the lock go
// only once both goroutines wait for it (waitsForConnLock): there nothing but the lock's release
// ends their wait, and neither the window nor nats.go counts the callers the lock holds back.
//
// The controls: nats.go's lock is held once both wait for it (RequireLockHeld), and both answer
// once the lock is let go. The negative control is a pin that reads nats.go's status within
// 100 ms on every send: it takes the held write for a lost connection, and the send and the Probe
// answer ErrUnavailable, which costs the outbox the publisher hold for a connection that never
// dropped. Their goroutines then wait in that read's bound and never for nats.go's lock, and they
// answer while the write still holds it, which fails the row: the row lets the lock go only once
// both wait for it, so a loaded machine only makes that answer come later.
func TestAWindowDoesNotTakeAHeldWriteForALostConnection(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithPublishAcknowledgementClock(clocktest.Held()))
	w := client.WindowUntil(nil).(*window)
	if err := firstSend(t, w, "control: the window's first send to pin the connection before the held write"); err != nil {
		t.Fatalf("control: the window's first send could not pin the connection: %v", err)
	}
	conn := client.Connection()
	thaw := hold.HoldWriteLock(t, conn)
	item := contracts.Envelope{
		EventID: fmt.Sprintf("held-write-%d", time.Now().UnixNano()), Source: "dispatch",
		Topic: "notifications.agent.held-write", DedupeKey: fmt.Sprintf("held.write.%d", time.Now().UnixNano()),
	}
	// PublishAsync writes on its caller's goroutine, so the send is made on one of its own. Each
	// goroutine sends its id first, so the row can read where it waits.
	sender, prober := make(chan uint64, 1), make(chan uint64, 1)
	sent := make(chan error, 1)
	go func() {
		sender <- goroutinetest.ID()
		sent <- <-w.PublishAsync(item)
	}()
	probed := make(chan error, 1)
	go func() {
		prober <- goroutinetest.ID()
		probed <- w.Probe(2 * time.Second)
	}()
	sending := testwait.Receive(t, "control: the send's goroutine to start", sender)
	probing := testwait.Receive(t, "control: the probe's goroutine to start", prober)
	testwait.Until(t, "the send and the probe to wait for nats.go's connection lock, which the write holds (the reading is their goroutines' states)", func() (string, bool) {
		select {
		case err := <-sent:
			t.Fatalf("the send answered %v while the write held nats.go's lock, want it to wait for the link", err)
		case err := <-probed:
			t.Fatalf("the probe answered %v while the write held nats.go's lock, want it to wait for the link", err)
		default:
		}
		traces := goroutinetest.Traces()
		sendState, sendWaits := waitsForConnLock(traces, sending)
		probeState, probeWaits := waitsForConnLock(traces, probing)
		return fmt.Sprintf("send %q, probe %q", sendState, probeState), sendWaits && probeWaits
	})
	testnats.RequireLockHeld(t, conn)
	thaw()
	for what, answer := range map[string]<-chan error{"send": sent, "probe": probed} {
		if err := testwait.Receive(t, "the "+what+" to answer once the lock was let go", answer); err != nil {
			t.Errorf("the %s of a window whose connection stayed connected under a held write answered %v, want nil", what, err)
		}
	}
}
