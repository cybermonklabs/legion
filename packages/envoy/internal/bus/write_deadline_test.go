package bus

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// If this test fails because it is brittle, delete it.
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
