package bus

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// If this test fails because it is brittle, delete it.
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
