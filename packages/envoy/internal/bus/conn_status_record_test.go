package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A request a caller makes under a lock of its own, on a connection that stays connected while a
// write holds nats.go's connection lock past ConnLockWait, is sent: nats.go reported nothing of the
// connection since the client followed it (followStatus), so the status record reads it connected
// (connLife.reportsUp) where the read of its status does not answer. The write is the fixture's
// (HoldWriteLockUnfrozen), as a write that a loaded box keeps under the lock, so the lock stays held
// until the row lets it go and no span decides the row. The request is admitted (connForRequest
// returned nil, so the request goes on to its watch of the connection, which waits for the lock)
// while the lock is held, and once the row lets the lock go it is sent and answered.
//
// The control is upWithinLockWait reading a status read that does not answer as down: the request
// answers ErrRequestLostWithConnection, unsent, while the lock is held, and the row fails at its
// read of the admission.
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
// The drain takes every report (noteStatus), so a row that needs a report of its own holds the
// drain at one it has taken (reportTaken) and puts reports on the listener itself, as nats.go
// does: a send that finds the listener full sends nothing.
//   - a report nats.go may have dropped, behind a listener the row filled: a drop is possible only
//     while the listener is full, and the drain reads that place as one a report may be missing
//     from (reportReading);
//   - a report waiting on the listener, which the record has not taken yet and which can say the
//     connection is down;
//   - a connection the bus has begun to close (markClosing): nats.go marks it CLOSED and flushes
//     its writer under its lock before it reports CLOSED, so no read or report makes it sure.
//
// The controls: noteStatus that trusts a report taken where one may be missing (the first row),
// reportsUp without its read of the reports still waiting (the second), or reportsUp and observed
// without closing (the third) leave the record sure, the request is admitted, and the row fails at
// its read of the answer. The watch, whose check reads the status with the lock and would make the
// record sure again, runs on a fake clock no row moves.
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
			status, sure, queued := life.status, life.sure, len(life.reports)
			life.mu.Unlock()
			t.Fatalf("a request under a lock after %s answered %v while a write held the lock (record: %v, sure %t, %d reports waiting), want ErrRequestLostWithConnection, unsent", what, err, status, sure, queued)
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
	// holdTheDrain holds the drain at the first report it takes that it reads for the life, and
	// answers the wait for it to be there and the release.
	holdTheDrain := func(t *testing.T, life *connLife) (held <-chan struct{}, release func()) {
		t.Helper()
		there, let := make(chan struct{}), make(chan struct{})
		var once sync.Once
		hold := func() {
			once.Do(func() {
				close(there)
				<-let
			})
		}
		life.reportTaken.Store(&hold)
		release = sync.OnceFunc(func() { close(let) })
		t.Cleanup(func() {
			release()
			life.reportTaken.Store(nil)
		})
		life.reports <- nats.RECONNECTING
		testwait.Receive(t, "the drain to take the row's first report and hold there", there)
		return there, release
	}
	// takenAll waits until the drain has taken every report on the listener.
	takenAll := func(t *testing.T, life *connLife, want uint64) {
		t.Helper()
		testwait.Until(t, "the drain to take every report the row put on the listener", func() (string, bool) {
			life.mu.Lock()
			taken, queued := life.statusTaken, len(life.reports)
			life.mu.Unlock()
			return fmt.Sprintf("%d of %d taken, %d waiting", taken, want, queued), taken >= want && queued == 0
		})
	}

	t.Run("a report nats.go may have dropped", func(t *testing.T) {
		t.Parallel()
		client, hold, life := followedLiveClient(t)
		mark := life.statusMark()
		_, release := holdTheDrain(t, life)
		// The listener is filled while the drain is held, so nats.go would drop the next report,
		// and the drain reads the place after the reports queued then as one a report may be
		// missing from. They are CONNECTED, so the record ends on a connected status.
		kept := 0
		for range cap(life.reports) {
			select {
			case life.reports <- nats.CONNECTED:
				kept++
			default:
			}
		}
		if kept != cap(life.reports) {
			t.Fatalf("control: the row put %d reports on a listener of %d, want it filled", kept, cap(life.reports))
		}
		select {
		case life.reports <- nats.CONNECTED:
			t.Fatal("control: the listener took a report past its room, so nothing was dropped")
		default:
		}
		release()
		takenAll(t, life, mark+1+uint64(kept))
		life.mu.Lock()
		status := life.status
		life.mu.Unlock()
		if status != nats.CONNECTED {
			t.Fatalf("control: the record holds %v after the reports the listener kept, want CONNECTED, the last of them", status)
		}
		requireLostUnderHeldLock(t, client, hold, life, "a report dropped behind a full listener")
	})

	t.Run("a report waiting on the listener", func(t *testing.T) {
		t.Parallel()
		client, hold, life := followedLiveClient(t)
		_, release := holdTheDrain(t, life)
		defer release()
		// The report the drain is held at is recorded already, so the row reads the connection
		// with the lock again, as the watch's check does, and only then puts its own report on the
		// listener: the record is sure and connected, with that report still to be taken.
		life.observed(life.statusMark(), nats.CONNECTED)
		life.reports <- nats.CONNECTED
		life.mu.Lock()
		sure, status, queued := life.sure, life.status, len(life.reports)
		life.mu.Unlock()
		if !sure || status != nats.CONNECTED || queued != 1 {
			t.Fatalf("control: the record holds %v, sure %t, with %d reports waiting; want a sure connected record and the row's one report", status, sure, queued)
		}
		requireLostUnderHeldLock(t, client, hold, life, "a report waiting on the listener")
	})

	t.Run("a connection the bus has begun to close", func(t *testing.T) {
		t.Parallel()
		client, hold, life := followedLiveClient(t)
		markClosing(client.Connection())
		life.observed(life.statusMark(), nats.CONNECTED)
		requireLostUnderHeldLock(t, client, hold, life, "the bus began to close the connection")
	})
}
