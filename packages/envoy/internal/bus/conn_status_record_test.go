package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestUnderALockWhileAWriteHoldsTheConnectionLockIsSent(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	admitted := make(chan struct{}, 1)
	client, hold := proxiedClient(t, withLossAtOnce(), WithStreamSubjectsRefresh(time.Hour), clientOption(func(o *connectOpts) {
		o.jetStreamWatchTaken = func() {
			if armed.Load() {
				select {
				case admitted <- struct{}{}:
				default:
				}
			}
		}
	}))
	release := hold.HoldWriteLockUnfrozen(t, client.Connection())
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	var sends atomic.Int64
	answered := make(chan error, 1)
	armed.Store(true)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(context.Context) (struct{}, error) {
			sends.Add(1)
			return struct{}{}, nil
		})
		answered <- err
	}()
	first := testwait.Until(t, "the request made while the write holds the lock to be admitted, or to answer", func() (string, bool) {
		select {
		case <-admitted:
			return "admitted", true
		case err := <-answered:
			return fmt.Sprintf("answered %v (unsent: %t) after %d sends", err, RequestUnsent(err), sends.Load()), true
		default:
			return "", false
		}
	})
	if first != "admitted" {
		t.Fatalf("a request under a lock on a connection that stayed connected while a write held its lock %s, want it admitted while the lock is held", first)
	}
	window := time.NewTimer(3 * ConnLockWait)
	defer window.Stop()
	select {
	case err := <-answered:
		t.Fatalf("admitted request answered %v during a live write after %d sends, want it to wait for the lock", err, sends.Load())
	case <-window.C:
	}
	testnats.RequireLockHeld(t, client.Connection())
	if life := followed(client.Connection()); life == nil || !life.reportsUp() {
		t.Fatal("the connection did not stay up during the held write")
	}
	release()
	if err := testwait.Receive(t, "the request's answer once the write let the lock go", answered); err != nil || sends.Load() != 1 {
		t.Fatalf("the admitted request answered %v after %d sends, want nil after one send", err, sends.Load())
	}
}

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
		client.afterInstall = func(nc *nats.Conn) { installed <- nc }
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

func TestAStatusRecordThatMayNotBeTheConnectionsStatusIsNotTakenForIt(t *testing.T) {
	t.Parallel()
	requireLostUnderHeldLock := func(t *testing.T, client *Client, hold *testnats.HandshakeHold, life *connLife, what string) {
		t.Helper()
		if !client.Connection().IsConnected() {
			t.Fatal("control: the connection is not connected, so the row cannot tell a record it distrusts from a connection that is down")
		}
		release := hold.HoldWriteLockUnfrozen(t, client.Connection())
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		defer cancel()
		err := client.connForRequest(WithLockHeld(ctx))
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
			life.mu.Lock()
			status, sure, queued := life.status, life.sure, len(life.states)
			life.mu.Unlock()
			t.Fatalf("a request under a lock after %s answered %v while a write held the lock (record: %v, sure %t, %d reports waiting on its listener), want ErrRequestLostWithConnection, unsent", what, err, status, sure, queued)
		}
	}
	followedLiveClient := func(t *testing.T) (*Client, *testnats.HandshakeHold, *connLife) {
		t.Helper()
		client, hold := proxiedClient(t, WithClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))
		life := followed(client.Connection())
		if life == nil || !life.reportsUp() {
			t.Fatal("control: the client's connection has no status record that reads it connected after its install")
		}
		return client, hold, life
	}

	t.Run("a report nats.go may have dropped", func(t *testing.T) {
		t.Parallel()
		client, hold, life := followedLiveClient(t)
		kept := 0
		for range cap(life.states) {
			select {
			case life.states <- nats.CONNECTED:
				kept++
			default:
			}
		}
		if kept != cap(life.states) {
			t.Fatalf("control: the row put %d reports on a listener of %d, want it filled", kept, cap(life.states))
		}
		select {
		case life.states <- nats.CONNECTED:
			t.Fatal("control: the listener took a report past its room, so nothing was dropped")
		default:
		}
		requireLostUnderHeldLock(t, client, hold, life, "a report dropped behind a full listener")
		life.mu.Lock()
		status := life.status
		life.mu.Unlock()
		if status != nats.CONNECTED {
			t.Fatalf("control: the record holds %v after the reports the listener kept, want CONNECTED, the last of them", status)
		}
	})

	t.Run("a read with the lock a report was taken after", func(t *testing.T) {
		t.Parallel()
		client, hold, life := followedLiveClient(t)
		mark := life.statusMark()
		life.states <- nats.RECONNECTING
		life.observed(mark, nats.CONNECTED)
		requireLostUnderHeldLock(t, client, hold, life, "a read with the lock a report was taken after")
	})

	t.Run("a connection the bus has begun to close", func(t *testing.T) {
		t.Parallel()
		client, hold, life := followedLiveClient(t)
		markClosing(client.Connection())
		life.observed(life.statusMark(), nats.CONNECTED)
		requireLostUnderHeldLock(t, client, hold, life, "the bus began to close the connection, before any report")
		life.states <- nats.CONNECTED
		requireLostUnderHeldLock(t, client, hold, life, "the bus began to close the connection, with a report taken after")
	})
}
