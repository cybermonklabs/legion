//go:build testhooks

package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAClientFollowsTheStatusOfEachConnectionItInstalls(t *testing.T) {
	t.Parallel()
	requireAdmittedUnderHeldLock := func(t *testing.T, client *Client, hold *testnats.HandshakeHold, which string) {
		t.Helper()
		release := hold.HoldWriteLockUnfrozen(t, client.Connection())
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		if err := client.connForRequest(WithLockHeld(ctx)); err != nil {
			t.Fatalf("a request under a lock on %s, while a write held its lock, answered %v (unsent: %t), want it admitted", which, err, RequestUnsent(err))
		}
	}
	t.Run("a replacement for a closed connection", func(t *testing.T) {
		t.Parallel()
		client, hold := proxiedClient(t, WithClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))
		closed := client.Connection()
		installed := make(chan *nats.Conn, 4)
		client.testHooks.afterInstall = func(nc *nats.Conn) { installed <- nc }
		closed.Close()
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		if err := client.ensureConnWithContext(ctx); err != nil {
			t.Fatalf("control: replace the closed connection: %v", err)
		}
		replacement := client.Connection()
		if replacement == closed {
			t.Fatal("control: the client still holds the connection that closed")
		}
		testwait.Until(t, "the install of the replacement the client holds to end", func() (string, bool) {
			select {
			case nc := <-installed:
				return "an install ended", nc == replacement
			default:
				return "no install ended", false
			}
		})
		requireAdmittedUnderHeldLock(t, client, hold, "the replacement the client installed")
	})
}
