package bus

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A client made with WithWriteDeadline closes while a write to a socket that takes no byte holds
// nats.go's connection lock, and the deadline is what ends that write. The link freezes and a write
// of nats.go's own parks in its socket (testnats.HandshakeHold.FreezeWrite), and the link is never
// thawed: only a write deadline ends the write, and Close, which waits for the lock, then takes it.
// The connection's write deadline is the client's (nats.go's FlusherTimeout, which
// WithWriteDeadline sets), and nats.go puts no other on a connected socket, so a write that ends
// with the deadline's error ended at the client's deadline. Without the option the write would hold
// the lock, and Close with it, for nats.go's default minute.
//
// The row reads how the write ended from the write's own answer (FrozenWrite.Ended), not from a
// proof, before Close, that the write is stalled for good (HoldStalledWrite). Each try of that proof
// reads every goroutine's stack and the kernel's account of the sockets, and on a loaded runner it
// took longer than the deadline: the deadline ended the write first, nats.go closed the socket the
// write had left part way, no write parked again on the frozen link, and the proof waited until the
// test binary's deadline. Close is called once the write is seen parked. On a runner slow enough
// that the deadline has ended the write by then, Close finds the lock free and returns at once, and
// the write's answer still says the deadline ended it, after at least the deadline.
//
// The client waits a minute before it reconnects (WithReconnectWait), longer than the row. Once the
// deadline has ended the write, nats.go closes the socket and redials after its reconnect wait, a
// second for a bus client, and the frozen proxy accepts that dial and relays nothing, so nats.go
// holds its lock through the handshake until the client's connect timeout (doReconnect, nats.go
// v1.55.0 nats.go:3555-3584). A Close that came after that redial would wait behind the handshake
// and not behind the write the row measures.
//
//nolint:paralleltest // it reads back something the whole process shares, every goroutine's stack, which FreezeWrite reads to find its parked write, and that read stops the world.
func TestAClientWithAWriteDeadlineClosesWithinItWhileAWriteIsFrozen(t *testing.T) {
	const deadline = 2 * time.Second
	client, hold := heldHandshakeClient(t, WithName(t.Name()), WithWriteDeadline(deadline), WithReconnectWait(time.Minute))
	conn := client.Connection()
	if conn.Opts.FlusherTimeout != deadline {
		t.Fatalf("the connection's write deadline is %s, want the client's %s", conn.Opts.FlusherTimeout, deadline)
	}
	frozen := hold.FreezeWrite(t, conn)
	if t.Failed() {
		return
	}

	testnats.Answers(t, "Close", func() error {
		client.Close()
		return nil
	})
	if !conn.IsClosed() {
		t.Fatal("Close returned, but the connection has not closed")
	}
	err, lasted := frozen.Ended(t)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the frozen write's publish answered %v after %s, want the write deadline's error (os.ErrDeadlineExceeded): another cause than the deadline ended the write", err, lasted)
	}
	if lasted < deadline {
		t.Fatalf("the frozen write's publish answered the deadline's error after %s, want at least the client's %s deadline", lasted, deadline)
	}
	t.Logf("the frozen write's publish answered the deadline's error after %s", lasted.Round(time.Millisecond))
}
