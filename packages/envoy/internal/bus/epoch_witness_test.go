package bus

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file read the loss epoch itself (captureOf, severableDialer.epoch), so they
// build on the code that has it alone. The rows that pin the same facts through observers of
// their own, and build on the code before it too, are in epoch_rows_test.go.

// epochCapture is captureOf(conn), failing the row when conn has no epoch: a connection the bus
// did not dial.
func epochCapture(t *testing.T, conn *nats.Conn) <-chan struct{} {
	t.Helper()
	epoch, ok := captureOf(conn)
	if !ok {
		t.Fatalf("the connection has no loss epoch: the bus did not dial it")
	}
	return epoch
}

// epochDialerOf is the bus's dialer of conn (severableDialer).
func epochDialerOf(t *testing.T, conn *nats.Conn) *severableDialer {
	t.Helper()
	dialer, ok := conn.Opts.CustomDialer.(*severableDialer)
	if !ok {
		t.Fatalf("the connection dials through %T, not the bus's severable dialer", conn.Opts.CustomDialer)
	}
	return dialer
}

// A capture of a connection's loss epoch takes neither the life's drain nor nats.go's connection
// lock: it returns at once with both held, a close of a socket of the connection after it closes
// its channel while the drain is still held, and a capture taken after that close is open. Once
// both are let go a second capture behaves the same. A capture is one atomic load of the epoch the
// connection's dialer keeps (captureOf), and nats.go's close of a socket swaps that epoch with no
// report in between (severableConn.notify), so a request takes its capture on its own goroutine
// before its send whatever nats.go's lock or the drain do meanwhile (design R13-6, which replaces
// the review's control of a capture through the drain's exchange, an exchange this design has
// none of).
//
// The row holds the drain of the connection's life at the report of a first drop
// (BeforeReportEndsLife), lets the connection reconnect, and takes nats.go's connection lock
// itself (HoldWriteLockUnfrozen). The capture must return within heldMargin, with the lock still
// held. The row lets the lock go and cuts the link: the drop's close must close the capture's
// channel while the life the drain would end at the first drop is still current, and the capture
// taken after the close must be a new, open channel. Then the drain is let go, the connection
// comes back, and a capture with nothing held must close at the next drop, the one after it open.
//
// It fails when a capture waits for the drain, as one that takes the epoch through an exchange the
// drain answers between reports does (mutation RM4): the capture taken while the drain holds a
// report does not return within heldMargin. Not parallel: the capture's bound is a span on the
// wall clock, which a row in parallel can stretch.
func TestACaptureNeedsNoDrainAndNoNatsLock(t *testing.T) {
	// Not parallel: the capture's bound is heldMargin on the wall clock, which a row beside it can stretch.
	client, hold := proxiedClient(t, WithName(t.Name()), WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	drainTook := make(chan struct{}, 1)
	releaseDrain := make(chan struct{})
	releaseDrainOnce := sync.OnceFunc(func() { close(releaseDrain) })
	t.Cleanup(releaseDrainOnce)
	BeforeReportEndsLife(conn, func() {
		select {
		case drainTook <- struct{}{}:
		default:
		}
		<-releaseDrain
	})
	life := followedLife(conn)
	if life == nil {
		t.Fatal("nothing follows the connection once BeforeReportEndsLife has followed it")
	}
	captureAtOnce := func(what string) <-chan struct{} {
		t.Helper()
		captured := make(chan (<-chan struct{}), 1)
		go func() {
			epoch, _ := captureOf(conn)
			captured <- epoch
		}()
		epoch, returned := testwait.Within(captured, heldMargin)
		if !returned {
			t.Fatalf("%s did not return within %s: a capture must take neither the life's drain nor nats.go's connection lock", what, heldMargin)
		}
		if epoch == nil {
			t.Fatalf("%s returned no epoch: the bus did not dial the connection", what)
		}
		return epoch
	}

	hold.Cut()
	testwait.Receive(t, "the drain to take the first drop's report and hold it there", drainTook)
	hold.Restore()
	epochAwaitStatus(t, conn, nats.CONNECTED, "the connection to reconnect while the drain holds the first drop's report")
	release := hold.HoldWriteLockUnfrozen(t, conn)
	held := captureAtOnce("the capture taken while the drain holds a report and the row holds nats.go's connection lock")
	testnats.RequireLockHeld(t, conn)
	if epochClosedNow(held) {
		t.Fatal("the capture taken while the drain and nats.go's lock were held is closed before any drop since")
	}
	release()

	hold.Cut()
	testwait.Receive(t, "the next drop's close to close the capture taken while both were held, the drain still held", held)
	if !lifeCurrent(life) {
		t.Fatal("the life the drain holds at the first drop's report has ended: the row needs the drop's close while the drain is still held")
	}
	_ = conn.Status() // the status read waits for the hold in which processOpErr closed the socket
	after := captureAtOnce("the capture taken after the drop's close, the drain still held")
	if after == held || epochClosedNow(after) {
		t.Fatalf("the capture taken after the drop's close is the closed one (same channel: %t, closed: %t), want a new open epoch", after == held, epochClosedNow(after))
	}
	releaseDrainOnce()
	testwait.Receive(t, "the life the drain held to end once the drain is let go", life)

	hold.Restore()
	epochAwaitStatus(t, conn, nats.CONNECTED, "the connection to reconnect with nothing held")
	second := captureAtOnce("the capture taken with neither the drain nor nats.go's lock held")
	if epochClosedNow(second) {
		t.Fatal("the capture taken with nothing held is closed before any drop since")
	}
	hold.Cut()
	testwait.Receive(t, "the drop's close to close the capture taken with nothing held", second)
	_ = conn.Status()
	next := captureAtOnce("the capture taken after that drop's close")
	if next == second || epochClosedNow(next) {
		t.Fatalf("the capture taken after the second drop's close is the closed one (same channel: %t, closed: %t), want a new open epoch", next == second, epochClosedNow(next))
	}
	hold.Restore()
}

// The bus's own connection, through its own dialer, gives the loss epoch the fact
// TestANonterminalFailedReconnectClosesNoSocket pins on a raw connection: reconnect attempts that
// fail short of a usable connection move no epoch, so a request the connection took while down
// keeps nats.go's own refusal (C6, design R2-3). The row drives the same steps through a handshake
// hold: the drop of the established connection, which must close the epoch captured before it (the
// epoch's positive control); two attempts whose dial the cut proxy accepted and closed; one attempt
// whose held handshake a cut ended; and one attempt whose handshake succeeded and whose flush of
// the pending buffer failed (socketWriteShort fails it; a flush the row makes while the connection
// is down leaves its PING in that buffer, and the connection reads RECONNECTING again once it
// failed), after which the row cuts the link so that attempt's read loop ends. The connection then
// reconnects, and the epoch captured after the drop must still be open. The next drop of the
// established connection must close it, the positive control at the end. A nats.go that closed a
// failed attempt's socket fails it at the epoch read after the attempts. Not parallel: the socket
// seam is process-global (sever.go); the row filters it to its own dialer, and no other row runs
// while it does.
func TestANonterminalFailedReconnectMovesNoEpoch(t *testing.T) {
	// Not parallel: socketWriteShort is process-global (sever.go); the row filters it to its own dialer.
	client, hold := proxiedClient(t, answered(t, WithName(t.Name()), WithReconnectWait(shortReconnectWait))...)
	conn := client.Connection()
	dialer := epochDialerOf(t, conn)
	if _, err := conn.Subscribe("epoch.failed-reconnect", func(*nats.Msg) {}); err != nil {
		t.Fatalf("subscribe, for a subscription nats.go sends again after each handshake: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	flushes := newEpochPendingFlushes()
	pendingFlush := func(c *severableConn, b []byte) (int, error, bool) {
		if c.dialer != dialer || !flushes.fails(c, b) {
			return 0, nil, false
		}
		return 0, errEpochPendingFlushFailed, true
	}
	socketWriteShort.Store(&pendingFlush)
	t.Cleanup(func() { socketWriteShort.Store(nil) })

	dropped := epochCapture(t, conn)
	hold.Cut()
	testwait.Receive(t, "the drop of the established connection to close the epoch captured before it (the epoch's positive control)", dropped)
	_ = conn.Status() // the status read waits for the hold in which processOpErr closed the socket
	down := epochCapture(t, conn)
	before := conn.Stats().Reconnects
	epochAwaitReconnects(t, conn, before+2, "two reconnect attempts whose dial the cut proxy accepted and closed")

	hold.HoldReconnectUntilEnded(t, conn)
	hold.Cut()
	testnats.AwaitLockFree(t, conn)
	afterHeld := conn.Stats().Reconnects
	epochAwaitReconnects(t, conn, afterHeld+1, "an attempt after the one whose held handshake the cut ended")

	epochFlushWhileDown(t, conn)
	flushes.arm()
	hold.Release()
	hold.Restore()
	flushes.awaitFailed(t)
	epochRequirePendingFlushFailed(t, conn)
	hold.Cut()
	failedFlush := conn.Stats().Reconnects
	epochAwaitReconnects(t, conn, failedFlush+1, "an attempt after the one whose pending flush failed")
	hold.Restore()
	epochAwaitStatus(t, conn, nats.CONNECTED, "the connection to reconnect once the link is restored")

	if epochClosedNow(down) {
		t.Fatal("the epoch captured after the drop closed by the time the connection reconnected: an accepted-socket failed handshake or the failed pending flush moved it, where nats.go closes no socket for either (nats.go v1.55.0:3581-3588, :3603-3612)")
	}
	hold.Cut()
	testwait.Receive(t, "the next drop of the established connection to close the epoch captured after the first (the epoch's positive control at the end)", down)
	hold.Restore()
}

// Each close nats.go makes of one socket moves the loss epoch once, while the epoch that socket's
// own previous close installed is still the current one, and a close of a socket after a later
// socket has moved the epoch moves nothing (severableConn.notify, design R2-4 as R3.2 and R3.5
// restate it). nats.go closes a socket whose write broke part way and keeps it as its connection's
// socket (natsWriter.flush, nats.go v1.55.0:2392-2394); the second close of that socket, which ends
// it for good, comes from the read loop's processOpErr (:3665), from ForceReconnect (:2676), or from
// a terminal close (the deferred close of :6280). The first two move the epoch before the client's
// disconnect callback runs, since nats.go pushes that callback from the reconnect it starts in the
// same hold as the close or after it.
//
// Each sub-row connects a client of its own through a proxy, makes one write of the established
// socket short with an error (socketWriteShort), and holds the read loop's failed read before
// nats.go receives it (socketReadFails), so the second close comes only from what the sub-row does.
// The first close must close the epoch captured before it, and the capture taken after it must be
// open; the second close must close that capture, and the capture taken after it must be open; for
// processOpErr and ForceReconnect, the client's disconnect callback must find both moves made.
// ForceReconnect's own flush finds nothing buffered here and writes nothing, so its close is the
// socket's second, after the partial write of the flusher (nats.go's ForceReconnect writes what is
// buffered under the same hold as its close, and nothing a row can drive deterministically leaves
// a buffer for it to write part of). The last sub-row lets one socket drop, the next one drop
// after it, and then closes the first socket once more itself: nats.go v1.55.0 makes no such late
// close (sever.go states the assumption), so the sub-row stands in for any, and the epoch must not
// move. A notify that moves the epoch at every close (mutation RM10) fails the last sub-row; one
// that moves it only at a socket's first close (mutation RM11, R2's once guard) fails the others.
// Not parallel: the socket seams are process-global (sever.go); each sub-row filters them to its
// own dialer, and no other row runs while it does.
func TestEachCloseOfOneSocketMovesTheEpochOnce(t *testing.T) {
	// Not parallel: socketWriteShort and socketReadFails are process-global (sever.go).
	// partWritten connects a client, makes one write of its established socket short and holds
	// the read loop's failed read of that socket, and returns the client's connection, the socket,
	// the epoch captured before the short write, the one captured after its close, the func that
	// lets the read loop go, and where the client's disconnect callback reports which of the two
	// epochs it found closed.
	type partWritten struct {
		conn        *nats.Conn
		socket      *severableConn
		first, next <-chan struct{}
		releaseRead func()
		atCallback  <-chan [2]bool
	}
	writePart := func(t *testing.T) partWritten {
		t.Helper()
		proxy := testnats.StartProxy(t, testnats.URL(t))
		client, err := Connect([]string{proxy.URL()}, answered(t, WithName(t.Name()), WithReconnectWait(shortReconnectWait))...)
		if err != nil {
			t.Fatalf("connect through the proxy: %v", err)
		}
		t.Cleanup(func() { closeClient(t, client) })
		conn := client.Connection()
		dialer := epochDialerOf(t, conn)
		var writeArmed atomic.Bool
		var short atomic.Pointer[severableConn]
		written, readHeld, releaseRead := make(chan struct{}), make(chan struct{}), make(chan struct{})
		releaseReadOnce := sync.OnceFunc(func() { close(releaseRead) })
		var heldOnce sync.Once
		shortWrite := func(c *severableConn, b []byte) (int, error, bool) {
			if c.dialer != dialer || !writeArmed.CompareAndSwap(true, false) {
				return 0, nil, false
			}
			short.Store(c)
			close(written)
			return max(1, len(b)/2), errEpochShortWrite, true
		}
		readFails := func(c *severableConn) {
			if c != short.Load() {
				return
			}
			held := false
			heldOnce.Do(func() { held = true })
			if held {
				close(readHeld)
				<-releaseRead
			}
		}
		socketWriteShort.Store(&shortWrite)
		socketReadFails.Store(&readFails)
		t.Cleanup(func() {
			socketWriteShort.Store(nil)
			socketReadFails.Store(nil)
			releaseReadOnce()
		})

		var mu sync.Mutex
		var first, next <-chan struct{}
		atCallback := make(chan [2]bool, 1)
		disconnected := conn.DisconnectErrHandler()
		conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
			mu.Lock()
			seen := [2]bool{epochClosedNow(first), epochClosedNow(next)}
			mu.Unlock()
			select {
			case atCallback <- seen:
			default:
			}
			if disconnected != nil {
				disconnected(nc, err)
			}
		})

		mu.Lock()
		first = epochCapture(t, conn)
		mu.Unlock()
		writeArmed.Store(true)
		if err := conn.Publish("epoch.part-written", []byte("part written")); err != nil {
			t.Fatalf("publish the write the seam makes short: %v", err)
		}
		testwait.Receive(t, "the established socket's write the seam makes short", written)
		testwait.Receive(t, "the read loop's failed read of the socket nats.go closed at the short write, held before nats.go sees it", readHeld)
		if !epochClosedNow(first) {
			t.Fatal("the close nats.go made of the socket whose write broke part way left the epoch captured before it open")
		}
		mu.Lock()
		next = epochCapture(t, conn)
		mu.Unlock()
		if next == first || epochClosedNow(next) {
			t.Fatalf("the capture taken after the partial write's close is the closed one (same channel: %t, closed: %t), want the open epoch that close installed", next == first, epochClosedNow(next))
		}
		return partWritten{conn: conn, socket: short.Load(), first: first, next: next, releaseRead: releaseReadOnce, atCallback: atCallback}
	}
	// requireSecondMove requires the second close of the socket to have closed the epoch the
	// partial write's close installed, and a capture after it to be open.
	requireSecondMove := func(t *testing.T, part partWritten, what string) {
		t.Helper()
		testwait.Receive(t, what+" to close the epoch the partial write's close installed", part.next)
		_ = part.conn.Status()
		after := epochCapture(t, part.conn)
		if after == part.next || epochClosedNow(after) {
			t.Fatalf("the capture taken after %s is the closed one (same channel: %t, closed: %t), want the open epoch that close installed", what, after == part.next, epochClosedNow(after))
		}
	}
	requireMovedByTheCallback := func(t *testing.T, part partWritten) {
		t.Helper()
		seen := testwait.Receive(t, "the client's disconnect callback", part.atCallback)
		if !seen[0] || !seen[1] {
			t.Fatalf("the client's disconnect callback found the epoch before the partial write closed: %t, and the one after it closed: %t; want both moves made by then", seen[0], seen[1])
		}
	}

	t.Run("a partial write, then the read loop's processOpErr", func(t *testing.T) {
		part := writePart(t)
		part.releaseRead()
		// nats.go pushes the disconnect callback from the reconnect processOpErr starts after its
		// close, so the callback's reading is taken after that close.
		requireMovedByTheCallback(t, part)
		requireSecondMove(t, part, "processOpErr's close of the socket")
	})
	t.Run("a partial write, then ForceReconnect", func(t *testing.T) {
		part := writePart(t)
		if err := part.conn.ForceReconnect(); err != nil {
			t.Fatalf("ForceReconnect on the connection whose socket nats.go closed at the partial write: %v", err)
		}
		if !epochClosedNow(part.next) {
			t.Fatal("ForceReconnect's close of the socket, made before it returned, left the epoch the partial write's close installed open")
		}
		requireSecondMove(t, part, "ForceReconnect's close of the socket")
		part.releaseRead()
		requireMovedByTheCallback(t, part)
	})
	t.Run("a partial write, then a terminal close", func(t *testing.T) {
		part := writePart(t)
		part.conn.Close()
		if !epochClosedNow(part.next) {
			t.Fatal("the terminal close's close of the socket, deferred to the end of Close, left the epoch the partial write's close installed open")
		}
		requireSecondMove(t, part, "the terminal close's close of the socket")
		part.releaseRead()
	})
	t.Run("a close of a socket after a later socket has moved the epoch", func(t *testing.T) {
		proxy := testnats.StartProxy(t, testnats.URL(t))
		client, err := Connect([]string{proxy.URL()}, answered(t, WithName(t.Name()), WithReconnectWait(shortReconnectWait))...)
		if err != nil {
			t.Fatalf("connect through the proxy: %v", err)
		}
		t.Cleanup(func() { closeClient(t, client) })
		conn := client.Connection()
		dialer := epochDialerOf(t, conn)
		var dropped atomic.Pointer[severableConn]
		readFails := func(c *severableConn) {
			if c.dialer == dialer {
				dropped.CompareAndSwap(nil, c)
			}
		}
		socketReadFails.Store(&readFails)
		t.Cleanup(func() { socketReadFails.Store(nil) })

		first := epochCapture(t, conn)
		proxy.Cut()
		testwait.Receive(t, "the first socket's drop to close the epoch captured before it", first)
		retired := dropped.Load()
		if retired == nil {
			t.Fatal("the seam saw no failed read of the first socket before its drop moved the epoch")
		}
		proxy.Restore()
		epochAwaitStatus(t, conn, nats.CONNECTED, "the connection to reconnect on a second socket")
		second := epochCapture(t, conn)
		proxy.Cut()
		testwait.Receive(t, "the second socket's drop to close the epoch the first socket's close installed", second)
		_ = conn.Status()
		down := epochCapture(t, conn)
		if down == second || epochClosedNow(down) {
			t.Fatalf("the capture taken after the second socket's drop is the closed one (same channel: %t, closed: %t), want a new open epoch", down == second, epochClosedNow(down))
		}
		_ = retired.Close()
		if epochClosedNow(down) {
			t.Fatal("a close of the first socket, after the second socket's drop moved the epoch, moved it again: a request the connection took while down would end at a close of a socket none of its bytes went out on")
		}
		proxy.Restore()
	})
}

// A connection's first connect that fails moves no epoch a capture has loaded: a request on the
// installed connection loads the epoch only once the client has installed it, and the failure's
// close comes before (design R2-5). In the foreground each failed try dials through a dialer of its
// own (connectTrying, connect.go), so its close moves an epoch the installed connection never has;
// in the background nats.go closes the failed first socket inside its own Connect (nats.go v1.55.0
// connect, :3024) before it returns the connection the client installs.
//
// The foreground sub-row's first try meets a cut proxy, which accepts the dial and closes it, so
// its handshake fails; the row restores the proxy and moves the connect's dial clock past its
// wait (WithDialClock), and the second try connects. The background sub-row starts with the proxy
// cut (WithConnectInBackground), lets two background attempts fail the same way, and restores the
// proxy. In each, the capture taken once the client installed its connection must be open, and
// must stay open until the installed connection's own drop closes it, the capture's positive
// control. A capture taken before the connect returned (a premature-exposure mutation, which
// shares one dialer across a connect's tries and answers the epoch the dialer was made with) is
// closed by the failed try's close, and fails both.
func TestAnInitialConnectFailureMovesNoLoadedEpoch(t *testing.T) {
	t.Parallel()
	t.Run("foreground: each failed try dials through a dialer of its own", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		dialClock := clocktest.New(start)
		proxy := testnats.StartProxy(t, testnats.URL(t))
		proxy.Cut()
		type connected struct {
			client *Client
			err    error
		}
		options := answered(t, WithName(t.Name()), WithDialClock(dialClock), WithReconnectWait(shortReconnectWait))
		result := make(chan connected, 1)
		go func() {
			client, err := Connect([]string{proxy.URL()}, options...)
			result <- connected{client: client, err: err}
		}()
		dialClock.AwaitArmedAt(t, "the connect's wait after its first try, whose handshake the cut proxy failed", start.Add(connectRetryWait))
		proxy.Restore()
		dialClock.Set(start.Add(connectRetryWait))
		got := testwait.Receive(t, "the connect's second try", result)
		if got.err != nil {
			t.Fatalf("connect on its second try: %v", got.err)
		}
		t.Cleanup(func() { closeClient(t, got.client) })
		conn := got.client.Connection()
		epoch := epochCapture(t, conn)
		if epochClosedNow(epoch) {
			t.Fatal("the capture taken once the client installed its connection is closed: the first try's failed handshake, closed inside that try's own connect, moved the epoch requests on the installed connection load")
		}
		proxy.Cut()
		testwait.Receive(t, "the installed connection's drop to close the epoch captured after install (the capture's positive control)", epoch)
		proxy.Restore()
	})
	t.Run("background: the failed first socket closes inside nats.go's Connect", func(t *testing.T) {
		t.Parallel()
		proxy := testnats.StartProxy(t, testnats.URL(t))
		proxy.Cut()
		client, err := Connect([]string{proxy.URL()}, answered(t, WithName(t.Name()), WithConnectInBackground(), WithReconnectWait(shortReconnectWait))...)
		if err != nil {
			t.Fatalf("connect in the background through the cut proxy: %v", err)
		}
		t.Cleanup(func() { closeClient(t, client) })
		conn := client.Connection()
		epoch := epochCapture(t, conn)
		if epochClosedNow(epoch) {
			t.Fatal("the capture taken once the client installed its background connection is closed: the first connect's failed handshake, closed inside nats.go's Connect before the client installed the connection, moved the epoch requests on it load")
		}
		before := conn.Stats().Reconnects
		epochAwaitReconnects(t, conn, before+2, "two background attempts whose dial the cut proxy accepted and closed")
		if epochClosedNow(epoch) {
			t.Fatal("a background attempt whose handshake failed closed the epoch captured after install")
		}
		proxy.Restore()
		epochAwaitStatus(t, conn, nats.CONNECTED, "the background connection to connect once the proxy is restored")
		if epochClosedNow(epoch) {
			t.Fatal("the background connection's first successful handshake closed the epoch captured after install")
		}
		proxy.Cut()
		testwait.Receive(t, "the connection's drop to close the epoch captured after install (the capture's positive control)", epoch)
		proxy.Restore()
	})
}
