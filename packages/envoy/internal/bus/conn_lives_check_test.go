package bus

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAConnectionsOwnCheckKeepsALifeAfterACleanReconnect(t *testing.T) {
	t.Parallel()
	t.Run("one missed report", func(t *testing.T) {
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithClock(movedAtTheGiveUp(t, clocktest.Held())))
		conn := client.Connection()
		old := client.WindowUntil(nil).(*window)
		if err := firstSend(t, old, "control: the old window's first send to pin the connection before the missed report"); err != nil {
			t.Fatalf("control: pin the old window: %v", err)
		}
		life := lifeOf(conn)
		conn.RemoveStatusListener(life.reports)
		stale := dropAndPin(t, client, conn, hold)
		life.check()
		requireStale(t, old, "the old window after one missed report")
		requireStale(t, stale, "the window pinned before the missed report was found")
		requireFresh(t, client, "one missed report")
	})

	t.Run("a drop between life and connected reads", func(t *testing.T) {
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithClock(movedAtTheGiveUp(t, clocktest.Held())))
		conn := client.Connection()
		testnats.OwnConnectTimeout(t, conn)
		w := client.WindowUntil(nil).(*window)
		original := lifeOf(conn).current()
		hookFailed := make(chan error, 1)
		ended := make(chan struct{})
		failed := func(err error) {
			select {
			case hookFailed <- err:
			default:
			}
		}
		var once sync.Once
		var held <-chan struct{}
		startDrop := func() {
			once.Do(func() {
				held = hold.Hold()
				if err := waitInHook("control: nats.go's report of the drop to end the old life", original, ended); err != nil {
					failed(err)
				}
			})
		}
		releaseAfterCount := func() {
			if err := waitInHook("the reconnect handshake to reach the hold", held, ended); err != nil {
				failed(err)
				return
			}
			hold.Release()
		}
		w.afterConnected.Store(&startDrop)
		w.pinCountRead.Store(&releaseAfterCount)
		t.Cleanup(func() {
			w.afterConnected.Store(nil)
			w.pinCountRead.Store(nil)
			close(ended)
			hold.Release()
		})
		pinned := firstSend(t, w, "the window's first send to pin the life after the staged drop and reconnect (its wait for a connection is on the held window clock)")
		select {
		case err := <-hookFailed:
			t.Fatalf("a hook of the staged drop failed: %v; the pin answered %v", err, pinned)
		default:
		}
		if pinned != nil {
			t.Fatalf("a window whose life read the drop before connected answered %v, want nil", pinned)
		}
		life := lifeOf(conn)
		life.check()
		life.check()
		if err := w.pinToSend(); err != nil {
			t.Errorf("the window pinned after the reconnect answered %v after the checks, want nil", err)
		}
	})

	t.Run("a clean reconnect", func(t *testing.T) {
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithClock(movedAtTheGiveUp(t, clocktest.Held())))
		conn := client.Connection()
		old := client.WindowUntil(nil).(*window)
		if err := firstSend(t, old, "control: the old window's first send to pin the connection before the clean reconnect"); err != nil {
			t.Fatalf("control: pin the old window: %v", err)
		}
		life := lifeOf(conn)
		before := conn.Stats().Reconnects
		oldLife := old.life
		hold.Cut()
		hold.Restore()
		waitForLifeEnded(t, oldLife)
		w := pinAfterReconnect(t, client, conn, before)
		life.check()
		life.check()
		if err := w.pinToSend(); err != nil {
			t.Errorf("a window pinned after a clean reconnect answered %v after the checks, want nil", err)
		}
		requireStale(t, old, "the old window after the reported drop")
	})
}

func TestAConnectionsCheckKeepsALifePinnedAfterItsRead(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()), WithClock(movedAtTheGiveUp(t, clocktest.Held())))
	conn := client.Connection()
	old := client.WindowUntil(nil).(*window)
	if err := firstSend(t, old, "control: the old window's first send to pin the connection before the drop"); err != nil {
		t.Fatalf("control: pin the old window: %v", err)
	}
	life := lifeOf(conn)
	conn.RemoveStatusListener(life.reports)
	before := conn.Stats().Reconnects
	hold.Cut()
	cutUntilReconnecting(t, conn)
	hold.Restore()
	waitForReconnect(t, conn, before)

	var fresh *window
	read := func() {
		life.mu.Lock()
		current, pinnedAt := life.life == old.life, life.reconnects
		life.mu.Unlock()
		if !current || conn.Stats().Reconnects <= pinnedAt {
			t.Fatalf("control: the check read no life to end: old life current %v, pinned at %d reconnect(s), nats.go reports %d", current, pinnedAt, conn.Stats().Reconnects)
		}
		life.end(nats.RECONNECTING)
		waitForLifeEnded(t, old.life)
		fresh = client.WindowUntil(nil).(*window)
		if err := firstSend(t, fresh, "control: a new window's first send, in the check's read hook, to pin the connection's next life"); err != nil {
			t.Fatalf("control: a window's first send after the old life ended answered %v, want nil", err)
		}
		life.mu.Lock()
		next, nextPinnedAt := life.life, life.reconnects
		life.mu.Unlock()
		if fresh.conn != conn || fresh.life != next || nextPinnedAt != conn.Stats().Reconnects {
			t.Fatalf("control: the new window did not pin the connection's next life at nats.go's count: same connection %v, current life %v, pinned at %d reconnect(s), nats.go reports %d", fresh.conn == conn, fresh.life == next, nextPinnedAt, conn.Stats().Reconnects)
		}
	}
	life.checkRead.Store(&read)
	t.Cleanup(func() { life.checkRead.Store(nil) })
	if life.check() {
		t.Fatal("the check took the reconnected connection for a closed one")
	}
	if fresh == nil {
		t.Fatal("control: the check never reached its read hook")
	}
	if err := fresh.pinToSend(); err != nil {
		t.Errorf("a window pinned after the check read the count, and before it acted, answered %v, want nil", err)
	}
	requireStale(t, old, "the old window after the check")
}

func TestAWatchsReadLeavesALifeToAReportTheDrainHasNotTaken(t *testing.T) {
	t.Parallel()
	l := &connLife{reports: make(chan nats.Status, 10), checks: make(chan reconnectRead), settles: make(chan chan struct{}), quit: make(chan struct{}), life: make(chan struct{})}
	pinned := l.current()
	if !l.pinIf(pinned, 0) {
		t.Fatal("control: pin the hand-built life")
	}
	l.reports <- nats.RECONNECTING
	l.endReconnected(1)
	if l.current() != pinned {
		t.Fatal("a read past the pin ended the life while a report of the drop waited in the listener")
	}
	go l.drain()
	t.Cleanup(func() { l.end(nats.CLOSED) })
	waitForLifeEnded(t, pinned)
}

func dropAndPin(t *testing.T, client *Client, conn *nats.Conn, hold *testnats.HandshakeHold) *window {
	t.Helper()
	before := conn.Stats().Reconnects
	hold.Cut()
	cutUntilReconnecting(t, conn)
	hold.Restore()
	return pinAfterReconnect(t, client, conn, before)
}

func requireStale(t *testing.T, w *window, what string) {
	t.Helper()
	if err := w.pinToSend(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("%s answered %v, want ErrUnavailable", what, err)
	}
}

func requireFresh(t *testing.T, client *Client, after string) {
	t.Helper()
	w := client.WindowUntil(nil).(*window)
	if err := firstSend(t, w, "the first send of a fresh window after "+after+" to pin the connection"); err != nil {
		t.Errorf("a fresh window after %s answered %v, want nil", after, err)
	}
}

func waitForLifeEnded(t *testing.T, life <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "control: nats.go's report of the drop to end the old life", life)
}

func waitInHook(what string, ch, stop <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	default:
	}
	either := make(chan struct{})
	go func() {
		defer close(either)
		select {
		case <-ch:
		case <-stop:
		}
	}()
	if _, err := testwait.ReceiveInHelper("bus", what, either); err != nil {
		return err
	}
	select {
	case <-ch:
		return nil
	default:
		return fmt.Errorf("the row ended before %s", what)
	}
}

func cutUntilReconnecting(t *testing.T, conn *nats.Conn) {
	t.Helper()
	testwait.Until(t, "control: nats.go to read the connection as reconnecting once the link is cut", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.RECONNECTING
	})
}

func waitForReconnect(t *testing.T, conn *nats.Conn, before uint64) {
	t.Helper()
	testwait.Until(t, "control: nats.go to reconnect after the cut, with the reconnect counted", func() (string, bool) {
		status, reconnects := conn.Status(), conn.Stats().Reconnects
		return fmt.Sprintf("status %v, %d reconnect(s)", status, reconnects-before), status == nats.CONNECTED && reconnects != before
	})
}

func pinAfterReconnect(t *testing.T, client *Client, conn *nats.Conn, before uint64) *window {
	t.Helper()
	waitForReconnect(t, conn, before)
	w := client.WindowUntil(nil).(*window)
	if err := firstSend(t, w, "control: a new window's first send after the reconnect to pin the connection"); err != nil {
		t.Fatalf("control: a window's first send after the reconnect answered %v, want nil", err)
	}
	return w
}
