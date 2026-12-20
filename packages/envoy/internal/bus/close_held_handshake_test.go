package bus

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// awaitWaitingForNATSLock waits until the goroutine numbered id waits for nats.go's connection lock
// in frame, a method of nats.Conn as its stack names it (".(*Conn).Stats("). nats.go's lock is a
// RWMutex whose writers queue on its inner Mutex, so a writer waiting behind a held writer reads
// "sync.Mutex.Lock".
func awaitWaitingForNATSLock(t *testing.T, id uint64, frame, what string) {
	t.Helper()
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", id)
	testwait.Until(t, what, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.HasPrefix(trace, header) && strings.Contains(trace, frame)
	})
}

// A Close or a Drain made while the hub holds the handshake of the client's reconnect leaves the
// client's lock free while nats.go makes it wait: nats.go's Close and Stats wait for nats.go's
// connection lock, which the handshake holds, and the client calls them with its own lock let go,
// so every caller of that lock (Connection, a request's admission, a probe) is answered meanwhile
// rather than waiting for the handshake behind a shutdown.
//
// The row decides by events: the stop's goroutine waits for nats.go's lock in its call (Close, or
// Drain's Stats), and only then does the row call Connection, which must return while the
// handshake still holds that lock.
//
// The control is Close calling nats.go's Close, and Drain reading Stats, under the client's lock:
// Connection does not return while the handshake is held, and the row fails at the shared wait's
// give-up.
func TestAStopDuringAHeldHandshakeLeavesTheClientsLockFree(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name, frame string
		stop        func(c *Client, wait time.Duration)
	}{
		{"Close", ".(*Conn).Close(", func(c *Client, _ time.Duration) { c.Close() }},
		{"Drain", ".(*Conn).Stats(", func(c *Client, wait time.Duration) { _ = c.Drain(wait) }},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			client, hold := proxiedClient(t)
			conn := client.Connection()
			awaitHeld(t, hold.Hold())
			wait := ownWait(t)
			ids := make(chan uint64, 1)
			stopped := make(chan struct{})
			go func() {
				ids <- goroutinetest.ID()
				stop.stop(client, wait)
				close(stopped)
			}()
			id := testwait.Receive(t, stop.name+"'s goroutine to start", ids)
			awaitWaitingForNATSLock(t, id, stop.frame, stop.name+" to wait for nats.go's connection lock, which the held handshake holds")
			// A give-up leaves the hold's release to proxiedClient's cleanup, which runs before the
			// client's close.
			testwait.Returns(t, "client.Connection to return while "+stop.name+" waited for the held handshake (the stop held the client's lock)", func() {
				client.Connection()
			})
			testnats.RequireLockHeld(t, conn)
			hold.Release()
			testwait.Receive(t, stop.name+" to return once the hold was released", stopped)
		})
	}
}

// reconnectOnce drops c's connection conn through the hold's proxy and waits until nats.go has
// reconnected it in place and c has taken that reconnect's event and worked it through.
func reconnectOnce(t *testing.T, c *Client, hold *testnats.HandshakeHold, conn *nats.Conn) {
	t.Helper()
	c.mu.Lock()
	before := c.connEvents
	c.mu.Unlock()
	hold.Cut()
	hold.Restore()
	testwait.Until(t, "the client's connection to reconnect in place and the client to work that reconnect through", func() (string, bool) {
		c.mu.Lock()
		events := c.connEvents
		c.mu.Unlock()
		reconnects, done := conn.Stats().Reconnects, c.ReconnectWorkDone()
		return fmt.Sprintf("%d reconnect(s), %d connection event(s) since the drop, work done %t", reconnects, events-before, done), reconnects >= 1 && events > before && done
	})
}

// The reconnect callback of a client Drain has stopped (closeStopped) leaves the connection to the
// drain when the reconnect it reports is one the drain counted, though the drain reads that count
// (Stats) with the client's lock let go, once nats.go's connection lock lets it: the callback waits
// for the drain's count before it compares. A callback that compared with the count as it stood
// before the drain had read it would close the connection the drain is draining.
//
// The row holds nats.go's connection lock, so the drain waits in Stats with the client already
// stopped, and runs the callback of the connection's one reconnect then, as a callback nats.go
// queued behind the drain's stop runs. Once that callback waits (for the drain's count, or in
// nats.go's Stats) the row lets the lock go, and the drain's hook holds the drain, with the
// connection open, until the row has read whether the callback closed it.
//
// The control is closeStopped reading the drain's count without waiting for the drain to have
// read it: it reads 0 before the drain has written 1, and closes the connection.
func TestAReconnectTheDrainCountedLeavesTheConnectionToTheDrain(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t)
	conn := client.Connection()
	reconnectOnce(t, client, hold, conn)
	hooked, held := make(chan struct{}), make(chan struct{})
	letDrainGo := sync.OnceFunc(func() { close(held) })
	t.Cleanup(letDrainGo)
	client.AddDrainHook(func(context.Context) {
		close(hooked)
		<-held
	})
	release := hold.HoldWriteLockUnfrozen(t, conn)
	wait := ownWait(t)
	drainIDs := make(chan uint64, 1)
	drained := make(chan error, 1)
	go func() {
		drainIDs <- goroutinetest.ID()
		drained <- client.Drain(wait)
	}()
	awaitWaitingForNATSLock(t, testwait.Receive(t, "Drain's goroutine to start", drainIDs), ".(*Conn).Stats(", "Drain to wait in Stats, as it reads the reconnect count, for the nats.go connection lock the row holds")
	callbackIDs := make(chan uint64, 1)
	called := make(chan struct{})
	go func() {
		callbackIDs <- goroutinetest.ID()
		client.closeStopped(conn)
		close(called)
	}()
	callback := testwait.Receive(t, "the reconnect callback's goroutine to start", callbackIDs)
	waiting := fmt.Sprintf("goroutine %d [chan receive", callback)
	inStats := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", callback)
	testwait.Until(t, "the reconnect callback to wait, for the drain's count or in nats.go's Stats", func() (string, bool) {
		trace, _ := goroutinetest.Trace(callback)
		return trace, (strings.HasPrefix(trace, waiting) && strings.Contains(trace, ".(*Client).closeStopped(")) ||
			(strings.HasPrefix(trace, inStats) && strings.Contains(trace, ".(*Conn).Stats("))
	})
	release()
	testwait.Receive(t, "the reconnect callback to return once the row let nats.go's connection lock go", called)
	testwait.Receive(t, "the drain to reach its hook", hooked)
	if conn.IsClosed() {
		t.Fatal("the reconnect callback closed the connection whose reconnect the drain had counted, while the drain still held it")
	}
	letDrainGo()
	if err := testwait.Receive(t, "Drain's answer once its hook returned", drained); err != nil {
		t.Fatalf("Drain answered %v, want nil", err)
	}
}
