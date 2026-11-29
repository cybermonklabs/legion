package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client made with WithWriteDeadline closes while a write to a socket that takes no byte holds
// nats.go's connection lock. The link freezes and a write of nats.go's own stalls in its socket
// (testnats.HandshakeHold.HoldStalledWrite), and the link is never thawed: only the deadline ends
// the write, and Close, which waits for the lock, then takes it. Without the option the write
// would hold the lock, and Close with it, for nats.go's default minute.
//
// No verdict reads a clock, as INFRA-3149's answer for this option asks
// (dispatch://INFRA-3149/comment/3bd2a3bb-89d9-41e9-9fc9-243cd4e5b5e0): the deadline in force is
// read from the client's own NATS connection (Opts.FlusherTimeout, which a client without the
// option holds at nats.go's minute), Close's return is waited for through testwait, and what ended
// the write is read from the bus's own record of its socket. nats.go v1.55.0 returns a failed
// inline flush's error to the publish alone, neither as LastError nor to the async error handler,
// and the socket the bus handed nats.go (severableConn) records each failed write; the hold freezes
// the link and neither closes nor resets it, so the one write that can fail on it is the one the
// deadline ends. The deadline is short, and long enough for HoldStalledWrite to prove the stall
// before it passes.
func TestAClientWithAWriteDeadlineClosesWithinItWhileAWriteIsFrozen(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	const deadline = 500 * time.Millisecond
	client, hold := heldHandshakeClient(t, WithName(t.Name()), WithWriteDeadline(deadline))
	conn := client.Connection()
	if got := conn.Opts.FlusherTimeout; got != deadline {
		t.Fatalf("Opts.FlusherTimeout = %s, want %s from WithWriteDeadline", got, deadline)
	}
	socket := writeDeadlineSocket(t, conn)
	if socketWriteFailed(socket) {
		t.Fatal("the socket recorded a failed write before the link froze")
	}
	hold.HoldStalledWrite(t, conn)
	testnats.RequireLockHeld(t, conn)

	testwait.Returns(t, "Close after the frozen write ends", client.Close)
	if !conn.IsClosed() {
		t.Fatal("Close returned, but the connection has not closed")
	}
	if !socketWriteFailed(socket) {
		t.Fatal("Close returned, but the frozen socket did not record a failed write")
	}
}

// writeDeadlineSocket keeps the connection's one live socket so the test can read its write
// record even if the dialer no longer holds a live weak reference after Close.
func writeDeadlineSocket(t *testing.T, conn *nats.Conn) *severableConn {
	t.Helper()
	dialer, ok := conn.Opts.CustomDialer.(*severableDialer)
	if !ok {
		t.Fatalf("the connection uses %T, want a *severableDialer", conn.Opts.CustomDialer)
	}
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	var socket *severableConn
	for _, ref := range dialer.open {
		if live := ref.Value(); live != nil {
			if socket != nil {
				t.Fatal("the connection's dialer has more than one live socket before the freeze")
			}
			socket = live
		}
	}
	if socket == nil {
		t.Fatal("the connection's dialer has no live socket before the freeze")
	}
	return socket
}

// socketWriteFailed reads the socket's failed-write record without waiting for the NATS lock.
func socketWriteFailed(socket *severableConn) bool {
	socket.mu.Lock()
	defer socket.mu.Unlock()
	return socket.writeFailed
}
