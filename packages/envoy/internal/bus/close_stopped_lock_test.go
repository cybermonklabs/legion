package bus

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reconnect callback of a stopped client (closeStopped) reads nats.go's reconnect count
// (nats.Conn.Stats), which waits for nats.go's connection lock, with the client's own lock let go.
// nats.go holds its connection lock through a reconnect's dial and handshake, so a callback that
// waited for it holding the client's lock kept every caller of that lock (Connection, JS, Close
// among them) waiting for as long as the handshake was held. The row holds nats.go's connection
// lock itself (testnats.HandshakeHold.HoldWriteLockUnfrozen), as a held handshake does, runs
// closeStopped beside it, waits until its goroutine is blocked in nats.go's Stats (read off every
// goroutine's stack), and requires client.Connection() to complete and return the connection while
// closeStopped still has not returned, before letting nats.go's connection lock go.
//
// Control: closeStopped reading the reconnect count under the client's lock keeps
// client.Connection() waiting until nats.go's lock is let go, so the shared wait for
// client.Connection() gives up with "the client's lock stayed taken while closeStopped waited for
// nats.go's connection lock".
func TestAStoppedClientsReconnectCallbackLetsItsLockGoBeforeItReadsTheReconnectCount(t *testing.T) {
	// Not parallel: it reads back every goroutine's stack via runtime.Stack (goroutinetest.Traces)
	// to observe closeStopped waiting in nats.Conn.Stats.
	client, hold := heldHandshakeClient(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	defer release()
	returned := make(chan struct{})
	notReturned := func() {
		t.Helper()
		select {
		case <-returned:
			t.Fatal("closeStopped returned while the row held nats.go's connection lock")
		default:
		}
	}
	go func() {
		client.closeStopped(conn)
		close(returned)
	}()
	testwait.Until(t, "closeStopped to wait for nats.go's connection lock in its read of the reconnect count (the last read is its goroutine)", func() (string, bool) {
		notReturned()
		// The traceback names nats.go's package path with its dot escaped (nats%2ego), so the frame
		// is matched by its method alone.
		goroutine := goroutineOf("(*Client).closeStopped")
		if goroutine == "" {
			return "no goroutine is in (*Client).closeStopped", false
		}
		return goroutine, strings.Contains(goroutine, ".(*Conn).Stats(")
	})
	var got *nats.Conn
	testwait.Returns(t, "client.Connection to return (the client's lock stayed taken while closeStopped waited for nats.go's connection lock)", func() {
		got = client.Connection()
	})
	if got != conn {
		t.Fatalf("client.Connection() returned %p while closeStopped waited in Stats, want %p", got, conn)
	}
	notReturned()
	release()
	testwait.Receive(t, "closeStopped to return once the row let nats.go's connection lock go", returned)
}

// goroutineOf is the stack of the goroutine whose stack holds caller, read off every goroutine's
// stack, or "" when none does.
func goroutineOf(caller string) string {
	for _, goroutine := range goroutinetest.Traces() {
		if strings.Contains(goroutine, caller) {
			return goroutine
		}
	}
	return ""
}
