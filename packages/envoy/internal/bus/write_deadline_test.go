package bus

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A client made with WithWriteDeadline closes within its deadline and a second while a write to a
// socket that takes no byte holds nats.go's connection lock, and the deadline is what ends that
// write. The link freezes and a write of nats.go's own parks in its socket
// (testnats.HandshakeHold.FreezeWrite), and the link is never thawed: only the deadline ends the
// write, and Close, which waits for the lock, then takes it. Without the option the write would hold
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
	frozen := hold.FreezeWrite(t, conn)
	if t.Failed() {
		return
	}

	closing := time.Now()
	testnats.AnswersWithin(t, deadline+time.Second, "Close", func() error {
		client.Close()
		return nil
	})
	closed := time.Since(closing)
	if !conn.IsClosed() {
		t.Fatal("Close returned, but the connection has not closed")
	}
	err, lasted := frozen.Ended(t)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the frozen write's publish answered %v after %s, want the write deadline's error (os.ErrDeadlineExceeded): another cause than the deadline ended the write", err, lasted)
	}
	if lasted < deadline || lasted >= nats.DefaultFlusherTimeout {
		t.Fatalf("the frozen write's publish answered the deadline's error after %s, want at least the client's %s deadline and less than nats.go's default of %s", lasted, deadline, nats.DefaultFlusherTimeout)
	}
	t.Logf("Close returned %s after its call; the frozen write's publish answered the deadline's error after %s", closed.Round(time.Millisecond), lasted.Round(time.Millisecond))
}
