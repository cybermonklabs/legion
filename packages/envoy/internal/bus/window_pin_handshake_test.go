package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldHandshakeClient is a client of its own, owning the stream and connected with options, through
// a handshake hold of its own (testnats.HandshakeHold) on the package's shared server. The hold is
// released and the proxy restored before the client closes, since nats.go's Close waits for its
// connection lock, which a held handshake or a held write holds. Its windows run on the real clock,
// where a first send's wait for a connection ends at publishAcknowledgementTimeout, unless options
// set a window clock. The rows of this file and of conn_lives_check_test.go pass
// WithWindowClock(clocktest.Held()), a fake they never move, so a first send's wait for a connection
// and a Probe's flush are each ended by nothing but the answer the row waits for; they make each
// first send of such a window through firstSend, or on a goroutine of its own whose answer they
// Receive, so a pin that never comes fails the row naming it.
func heldHandshakeClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, options...)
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
// nats.go's ends a call the row waits for. The negative control is the pin as it was
// (ensureConnWithContext, Stats and current() under pinning): its answers do not come while the
// attempt is held, so the wait for them gives up, and its first sends do not both reach their wait
// for a connection while the handshake is held.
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
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
		w := client.WindowUntil(nil).(*window)
		if err := firstSend(t, w, "control: the window's first send to pin the connection before the hold"); err != nil {
			t.Fatalf("control: the window's first send could not pin the connection before the hold: %v", err)
		}
		hold.HoldReconnectUntilEnded(t, w.conn)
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
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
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
// reconnect counted, the hook entered, the client's reconnect hook run.
//
// The controls: nats.go reads the connection connected, with the reconnect counted, before the
// windows are checked; the client has heard of neither event at the first check, of the drop alone
// at the next, and of the reconnect by the last; and a window pinned after the client heard sends.
// The negative controls: a check that reads nothing of nats.go's until the client has heard of an
// event lets the old window send before the client hears of the drop; a check that takes any client
// event since the pin for a loss refuses the new window once the client heard.
func TestAWindowPinnedBeforeTheClientHearsOfAReconnectKeepsIt(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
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
//
// The controls: nats.go's lock is held while the send and the Probe wait (RequireLockHeld), and both
// answer once the lock is let go. The negative control is a pin that reads nats.go's status within
// 100 ms on every send: it takes the held write for a lost connection, and the send and the Probe
// answer ErrUnavailable, which costs the outbox the publisher hold for a connection that never
// dropped.
func TestAWindowDoesNotTakeAHeldWriteForALostConnection(t *testing.T) {
	// Not parallel: its negative control reads nats.go's status within 100 ms of the wall clock on
	// every send, which parallel load pushed past (#5217).
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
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
	// PublishAsync writes on its caller's goroutine, so the send is made on one of its own.
	sent := make(chan error, 1)
	go func() { sent <- <-w.PublishAsync(item) }()
	probed := make(chan error, 1)
	go func() { probed <- w.Probe(2 * time.Second) }()
	testwait.Span(t, 300*time.Millisecond, "a send or a probe kept waiting for nats.go's connection lock leaves no state to read: neither the window nor nats.go counts the callers the lock holds back, the client does real NATS I/O, which synctest cannot hold, and no later action of the row is ordered behind a call the lock holds")
	testnats.RequireLockHeld(t, conn)
	select {
	case err := <-sent:
		t.Fatalf("the send answered %v while the write held nats.go's lock, want it to wait for the link", err)
	case err := <-probed:
		t.Fatalf("the probe answered %v while the write held nats.go's lock, want it to wait for the link", err)
	default:
	}
	thaw()
	for what, answer := range map[string]<-chan error{"send": sent, "probe": probed} {
		if err := testwait.Receive(t, "the "+what+" to answer once the lock was let go", answer); err != nil {
			t.Errorf("the %s of a window whose connection stayed connected under a held write answered %v, want nil", what, err)
		}
	}
}

// A window's first send answers when its wait for a connection ends while a holder keeps the
// client's lock, as Client.ResendRefusedCore keeps it while it waits for nats.go's. Each row stops
// the send at a hook just before one of its takes of that lock, and holds the lock and arms the
// send's window (takeWindow) there, so the window ends only once the take has looked at it.
func TestAWindowsFirstSendAnswersAtItsWaitWhileTheClientsLockIsHeld(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, heldBound and heldMargin.
	t.Run("connection snapshot", func(t *testing.T) {
		windows := newTakeWindows()
		client, _ := heldHandshakeClient(t, WithWindowClock(windows))
		w := client.WindowUntil(nil).(*window)
		release, err := answerAtHeldTake(t, client, windows, w, func(reach func()) {
			w.connectionWaitEntered.Store(&reach)
		})
		requireEndedWait(t, err)
		release()
		requirePinsAgain(t, client)
	})

	t.Run("replacement install", func(t *testing.T) {
		windows := newTakeWindows()
		client, _ := replacingClient(t, windows)
		var installing atomic.Pointer[nats.Conn]
		release, err := answerAtHeldTake(t, client, windows, client.WindowUntil(nil).(*window), func(reach func()) {
			client.beforeReplacementInstall = func(nc *nats.Conn) {
				installing.CompareAndSwap(nil, nc)
				reach()
			}
		})
		requireEndedWait(t, err)
		nc := installing.Load()
		requireDisposed(t, nc)
		release()
		if client.Connection() == nc {
			t.Fatal("the client installed the replacement its first send gave up on")
		}
		requirePinsAgain(t, client)
	})

	t.Run("replacement disposal under the native lock", func(t *testing.T) {
		windows := newTakeWindows()
		client, hold := replacingClient(t, windows)
		var installing *nats.Conn
		var thaw func()
		release, err := answerAtHeldTake(t, client, windows, client.WindowUntil(nil).(*window), func(reach func()) {
			client.beforeReplacementInstall = func(nc *nats.Conn) {
				t.Cleanup(func() { client.beforeReplacementInstall = nil })
				installing = nc
				thaw = hold.HoldWriteLock(t, nc)
				reach()
			}
		})
		requireEndedWait(t, err)
		if installing == nil {
			t.Fatal("the first send reached the install of no replacement")
		}
		testnats.RequireLockHeld(t, installing)

		// Even IsClosed would wait for the native lock, so inspect only the disposal owner.
		connLives.mu.Lock()
		life := connLives.of[installing]
		owned := false
		if life != nil {
			life.mu.Lock()
			work := life.work
			owned = work != nil && work.retiring && !work.finished && life.retiring > 0
			life.mu.Unlock()
		}
		connLives.mu.Unlock()
		if !owned {
			t.Fatal("the rejected replacement had no registered unfinished disposal owner when the first send answered under the held native lock")
		}

		thaw()
		testwait.Returns(t, "the rejected replacement's registered disposal owner to finish after the native lock was released", life.joinWork)
		requireDisposed(t, installing)
		client.beforeReplacementInstall = nil
		release()
		if client.Connection() == installing {
			t.Fatal("the client installed the replacement its first send gave up on")
		}
		requirePinsAgain(t, client)
	})

	t.Run("pin snapshot", func(t *testing.T) {
		windows := newTakeWindows()
		client, _ := replacingClient(t, windows)
		release, err := answerAtHeldTake(t, client, windows, client.WindowUntil(nil).(*window), func(reach func()) {
			client.afterInstall = func(*nats.Conn) { reach() }
		})
		requireEndedWait(t, err)
		release()
		requirePinsAgain(t, client)
	})
}

// answerAtHeldTake holds the client's lock and arms the send's window while the send waits in the
// hook install places just before the take, so both are in force before the take's first look.
func answerAtHeldTake(t *testing.T, client *Client, windows *takeWindows, w *window, install func(reach func())) (release func(), err error) {
	t.Helper()
	reached, proceed := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(proceed) })
	install(sync.OnceFunc(func() {
		close(reached)
		<-proceed
	}))
	answer, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		answer <- w.pinToSend()
	}()
	held := false
	release = func() {
		if held {
			held = false
			client.mu.Unlock()
		}
		goOn()
		testwait.Receive(t, "the first send to return once the row let it go", finished)
	}
	t.Cleanup(release)
	testwait.Receive(t, "the first send to reach the take the row holds", reached)
	client.mu.Lock()
	held = true
	windows.last.Load().arm()
	goOn()
	return release, answerWithinTheHeldBound(t, "the first send whose take waits for the client's lock", answer)
}

func requireEndedWait(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the first send answered %v once its wait for a connection ended at a take of the held client lock, want ErrUnavailable with the wait's context.DeadlineExceeded", err)
	}
}

func requirePinsAgain(t *testing.T, client *Client) {
	t.Helper()
	if err := firstSend(t, client.WindowUntil(nil).(*window), "control: a new window's first send to pin a connection once the row let the client's lock go"); err != nil {
		t.Fatalf("control: a new window's first send, once the row let the client's lock go, answered %v, want nil", err)
	}
}

// replacingClient's connection is closed, so its next first send dials and installs a replacement.
// The recovery the close starts would dial one too, so the client's close hook holds it until the
// test ends.
func replacingClient(t *testing.T, windows *takeWindows) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	recovery := make(chan struct{})
	client, hold := heldHandshakeClient(t, WithWindowClock(windows), WithClosedHook(func() { <-recovery }))
	t.Cleanup(sync.OnceFunc(func() { close(recovery) }))
	client.Connection().Close()
	return client, hold
}

// requireDisposed passes a replacement the send dialled and did not install when the send's
// answer found it closed, or found it still the work of its connection's life, which then closes
// it. Ownership is read before the close, so an owned close that ends between the two reads passes;
// a close left to a goroutine nothing joins would outlive the client's Close.
func requireDisposed(t *testing.T, nc *nats.Conn) {
	t.Helper()
	if nc == nil {
		t.Fatal("the first send reached the install of no replacement")
	}
	connLives.mu.Lock()
	life := connLives.of[nc]
	connLives.mu.Unlock()
	owned := false
	if life != nil {
		life.mu.Lock()
		owned = life.work != nil
		life.mu.Unlock()
	}
	if nc.IsClosed() {
		return
	}
	if !owned {
		t.Fatal("the replacement the first send gave up on was neither closed nor owned by its connection's life when the send answered")
	}
	testwait.Returns(t, "the owned close of the replacement the first send gave up on", life.joinWork)
	if !nc.IsClosed() {
		t.Fatal("the replacement the first send gave up on was still open once its connection's owned work had finished")
	}
}

// After arming, Err ends the window just after reading its answer. A precheck followed by an
// unconditional Lock therefore cannot pass. Done waits until the next look, so a select/default
// precheck cannot pass either. AfterFunc delegates to the inner context to keep cancellation
// watchers from triggering these looks.
type takeWindow struct {
	context.Context
	cancel context.CancelCauseFunc

	mu       sync.Mutex
	armed    bool
	lookedAt bool
}

func (w *takeWindow) arm() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.armed = true
}

func (w *takeWindow) Value(any) any { return nil }

func (w *takeWindow) Done() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lookedAt {
		w.cancel(context.DeadlineExceeded)
	}
	w.lookedAt = w.armed
	return w.Context.Done()
}

func (w *takeWindow) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	err := context.Cause(w.Context)
	if w.armed {
		w.cancel(context.DeadlineExceeded)
	}
	return err
}

func (w *takeWindow) AfterFunc(f func()) func() bool {
	return context.AfterFunc(w.Context, f)
}

// takeWindows is a window clock (WithWindowClock) whose every wait for a connection is a takeWindow.
type takeWindows struct {
	*clocktest.Fake
	last atomic.Pointer[takeWindow]
}

func newTakeWindows() *takeWindows {
	return &takeWindows{Fake: clocktest.New(time.Now())}
}

func (c *takeWindows) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	inner, cancel := context.WithCancelCause(parent)
	w := &takeWindow{Context: inner, cancel: cancel}
	c.last.Store(w)
	return w, func() { cancel(context.Canceled) }
}
