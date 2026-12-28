package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func firstSend(t *testing.T, w *window, what string) (err error) {
	t.Helper()
	testwait.Returns(t, what, func() { err = w.pinToSend() })
	return err
}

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

func TestAWindowsFirstPinThatFindsNoConnectionWithinItsWaitSaysSo(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	if err := firstSend(t, client.WindowUntil(nil).(*window), "control: a window's first send to pin the connection before the hold"); err != nil {
		t.Fatalf("control: a window could not pin the connection before the hold: %v", err)
	}
	hold.HoldReconnectUntilEnded(t, client.Connection())
	err := client.WindowUntil(nil).(*window).pin(100 * time.Millisecond)
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no connection was pinned") || strings.Contains(err.Error(), ErrUnavailable.Error()) {
		t.Fatalf("a first send that found no connection within its wait answered %v, want ErrUnavailable holding the wait's end and saying no connection was pinned, not %q", err, ErrUnavailable)
	}
}

func TestAWindowsSendWhoseConnectionStateDrawsNoAnswerSaysSo(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	w := client.WindowUntil(nil).(*window)
	if err := firstSend(t, w, "control: a window's first send to pin the connection before its lock is held"); err != nil {
		t.Fatalf("control: a window could not pin the connection before its lock was held: %v", err)
	}
	hold.HoldWriteLock(t, client.Connection())
	_, err := w.observeToSend(time.Now().Add(50 * time.Millisecond))
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a send whose read of the connection's state drew no answer = %v, want ErrUnavailable and ErrReconnecting holding the window's end", err)
	}
	if text := err.Error(); !strings.Contains(text, "no answer") || strings.Contains(text, ErrUnavailable.Error()) || strings.Contains(text, ErrReconnecting.Error()) {
		t.Fatalf("a send whose read of the connection's state drew no answer reads %q, want it to say the state read drew no answer, not %q or %q", text, ErrUnavailable, ErrReconnecting)
	}
}

func TestAWindowsSendNATSGoHeldInItsFullBacklogSaysSo(t *testing.T) {
	t.Parallel()
	w := sharedServerClient(t).WindowUntil(nil).(*window)
	err := w.unsent(nats.ErrTooManyStalledMsgs, &nats.Msg{Subject: "envoy.backlog"})
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, nats.ErrTooManyStalledMsgs) {
		t.Fatalf("a send nats.go held in its full backlog of async publishes = %v, want ErrUnavailable holding nats.go's %v", err, nats.ErrTooManyStalledMsgs)
	}
	if text := err.Error(); !strings.Contains(text, "backlog") || strings.Contains(text, ErrUnavailable.Error()) {
		t.Fatalf("a send nats.go held in its full backlog of async publishes reads %q, want it to say the backlog was full, not %q: nothing was sent", text, ErrUnavailable)
	}
}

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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its negative control reads nats.go's status within 100 ms of the wall clock on every send, which parallel load pushed past (#5217).
func TestAWindowDoesNotTakeAHeldWriteForALostConnection(t *testing.T) {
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
