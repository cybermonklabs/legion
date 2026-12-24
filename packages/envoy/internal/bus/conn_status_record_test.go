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
	release()
	if err := testwait.Receive(t, "the request's answer once the write let the lock go", answered); err != nil || sends.Load() != 1 {
		t.Fatalf("the admitted request answered %v after %d sends, want nil after one send", err, sends.Load())
	}
}

<<<<<<< ours
// A status record that may not be the connection's status is not taken for it: a request under a
// lock whose read of the status does not answer, while a write holds nats.go's lock, answers
// ErrRequestLostWithConnection, unsent, until a read with the lock answers again
// (connLife.observed). The connection itself stays connected throughout, and the record is sure
// and reads it connected before each row acts, so only what the row did to the record decides it.
// Nothing waits on the record's listener, so each row puts its reports on it itself, as nats.go
// does: a send that finds it full sends nothing, and a read of the record takes what waits there
// (takeStates).
//   - a report nats.go may have dropped, behind a listener the row filled: a drop is possible only
//     while the listener is full, and the take reads that place as one a report may be missing
//     from (reportReading);
//   - a read made with nats.go's lock that a report was taken after, which the read must not
//     overwrite: the read is as old as that report or older, so it stands for nothing;
//   - a connection the bus has begun to close (markClosing): nats.go marks it CLOSED and flushes
//     its writer under its lock before it reports CLOSED, so neither a read made after the mark
//     nor a report taken after it makes the record sure.
//
// The controls: a take that trusts a report where one may be missing (the first row), an observed
// that overwrites the record although a report was taken since its mark (the second), or a take or
// an observed that does not read closing (the third, one for each of its two reads) leave the
// record sure, the request is admitted, and the row fails at its read of the answer. The watch,
// whose check reads the status with the lock and would make the record sure again, runs on a fake
// clock no row moves.
||||||| base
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

// A status record that may not be the connection's status is not taken for it: a request under a
// lock whose read of the status does not answer, while a write holds nats.go's lock, answers
// ErrRequestLostWithConnection, unsent, until a read with the lock answers again
// (connLife.observed). The connection itself stays connected throughout, and the record is sure
// and reads it connected before each row acts, so only what the row did to the record decides it.
// Nothing waits on the record's listener, so each row puts its reports on it itself, as nats.go
// does: a send that finds it full sends nothing, and a read of the record takes what waits there
// (takeStates).
//   - a report nats.go may have dropped, behind a listener the row filled: a drop is possible only
//     while the listener is full, and the take reads that place as one a report may be missing
//     from (reportReading);
//   - a read made with nats.go's lock that a report was taken after, which the read must not
//     overwrite: the read is as old as that report or older, so it stands for nothing;
//   - a connection the bus has begun to close (markClosing): nats.go marks it CLOSED and flushes
//     its writer under its lock before it reports CLOSED, so neither a read made after the mark
//     nor a report taken after it makes the record sure.
//
// The controls: a take that trusts a report where one may be missing (the first row), an observed
// that overwrites the record although a report was taken since its mark (the second), or a take or
// an observed that does not read closing (the third, one for each of its two reads) leave the
// record sure, the request is admitted, and the row fails at its read of the answer. The watch,
// whose check reads the status with the lock and would make the record sure again, runs on a fake
// clock no row moves.
=======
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

>>>>>>> theirs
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
