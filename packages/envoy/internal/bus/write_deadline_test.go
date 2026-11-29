package bus

import (
	"bytes"
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client made with WithWriteDeadline closes while a write to a socket that takes no byte holds
// nats.go's connection lock. The hold's proxy freezes the link and is never thawed while the client
// lives, so only the write deadline can end a write on it. The first publish that fails with the
// deadline's own error (os.ErrDeadlineExceeded) is the proof that a write stalled and that the
// deadline in force ended it: without the option the write would hold the lock for nats.go's
// minute, and the wait for that error gives up. The publisher goes on writing, so Close is called
// while a write on the frozen link holds the lock (testnats.AwaitLockHeld), waits for it, and
// takes the lock once the deadline ends that write. Whatever the order of these steps and the
// deadlines, the verdict is the same: no step races the deadline.
//
// No verdict reads a clock, as INFRA-3149's answer for this option asks
// (dispatch://INFRA-3149/comment/3bd2a3bb-89d9-41e9-9fc9-243cd4e5b5e0): the deadline in force is
// read from the client's own NATS connection (Opts.FlusherTimeout), Close's return is waited for
// through testwait, and what ended the write is read from the publish's error and from the bus's
// own record of its socket (severableConn.writeFailed).
func TestAClientWithAWriteDeadlineClosesWithinItWhileAWriteIsFrozen(t *testing.T) {
	t.Parallel()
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
	hold.Freeze()
	raw := fillFrozenWriteBuffer(t, socket)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	publishErrors := make(chan error, 1)
	go func() {
		defer close(publishErrors)
		// A publish of this size flushes under nats.go's connection lock.
		payload := make([]byte, 64<<10)
		for {
			select {
			case <-stop:
				return
			default:
			}
			err := conn.Publish("bus.write-deadline", payload)
			if err == nil {
				continue
			}
			select {
			case publishErrors <- err:
			case <-stop:
				return
			}
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				return
			}
		}
	}()

	err := testwait.Receive(t, "the write deadline's error from a publish on the frozen link", publishErrors)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("publish on the frozen link returned %v, want %v", err, os.ErrDeadlineExceeded)
	}
	if !socketWriteFailed(socket) {
		t.Fatal("the write deadline ended a publish, but the socket did not record a failed write")
	}
	if err := raw.Control(func(uintptr) {}); err != nil {
		t.Fatalf("the timed-out publish closed the frozen socket instead of leaving it for the next write: %v", err)
	}

	// Drain later errors so the publisher can keep trying writes until Close takes the lock.
	go func() {
		for range publishErrors {
		}
	}()
	testnats.AwaitLockHeld(t, conn)

	testwait.Returns(t, "Close after the frozen write ends", client.Close)
	if !conn.IsClosed() {
		t.Fatal("Close returned, but the connection has not closed")
	}
	if !socketWriteFailed(socket) {
		t.Fatal("Close returned, but the frozen socket did not record a failed write")
	}
}

// fillFrozenWriteBuffer fills the frozen socket's send queue and then lowers its limit below what
// the queue holds, so each later write of nats.go's sends no byte before its deadline ends it.
// nats.go v1.55.0 closes a socket whose write failed part way (natsWriter.flush), which would end
// the row's link and start a reconnect, and keeps a socket whose failed write sent nothing, so the
// next write stalls on it as the first did.
func fillFrozenWriteBuffer(t *testing.T, socket *severableConn) syscall.RawConn {
	t.Helper()
	tcp, ok := socket.socket.(*net.TCPConn)
	if !ok {
		t.Fatalf("the frozen socket is %T, want a *net.TCPConn", socket.socket)
	}
	if err := tcp.SetWriteBuffer(4 << 20); err != nil {
		t.Fatalf("increase the frozen socket's send buffer: %v", err)
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatalf("access the frozen socket: %v", err)
	}
	// The descriptor is nonblocking. The proxy can take one last read of at most 64 KiB.
	// Queue filler directly so no nats.go write can time out part way through setup.
	const frame = "PUB bus.write-deadline 0\r\n\r\n"
	filler := bytes.Repeat([]byte(frame), (64<<10)/len(frame))
	var queued int
	var writeErr error
	if err := raw.Control(func(fd uintptr) {
		for {
			n, err := syscall.Write(int(fd), filler)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				writeErr = err
				return
			}
			queued += n
			if n < len(filler) {
				return
			}
		}
	}); err != nil {
		t.Fatalf("access the frozen socket to fill its send buffer: %v", err)
	}
	if writeErr != nil && writeErr != syscall.EAGAIN || queued <= 64<<10 {
		t.Fatalf("fill the frozen socket's send buffer: queued %d bytes, error %v", queued, writeErr)
	}
	if err := tcp.SetWriteBuffer(1); err != nil {
		t.Fatalf("reduce the frozen socket's send buffer: %v", err)
	}
	return raw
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
