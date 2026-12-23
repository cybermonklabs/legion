//go:build testhooks

package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client follows the status of every connection it installs (followStatus), the one its
// constructor dials and each replacement for one nats.go closed (ensureConnWithContext), as the
// install's last step: a request under a lock of its caller's (WithLockHeld), made as the first read
// of the connection's status since its install while a write holds nats.go's lock past
// ConnLockWait, is admitted on each. The record is read from the install's own read of the status,
// which nothing else made: no request ran on the connection before the hold, and the client's
// watch runs on a fake clock the row never moves. The close also starts a replacement of the
// client's own (onClosed), which can install the connection while the row's call returns at once,
// finding it there, before that install has followed it; so the row waits for the install of the
// connection the client holds to end (afterInstall, which runs once the install's follow has
// returned or its context has ended; the row's context does not end first).
//
// The control is install and ensureConnWithContext following nothing: the connection then has no
// status record (or one no read with the lock has made sure), and each admission answers
// ErrRequestLostWithConnection, unsent.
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
	t.Run("the constructor's connection", func(t *testing.T) {
		t.Parallel()
		client, hold := proxiedClient(t, WithClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))
		requireAdmittedUnderHeldLock(t, client, hold, "the connection the constructor installed")
	})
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
