package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file pin the facts the loss epoch rests on (sever.go, severableDialer) through
// observers that need nothing of the epoch's own, so they build and pass on the code before it as
// on the code after it: which sockets of a connection nats.go v1.55.0 closes, counted by a dialer of
// the row's own, and a request that went into the buffer of a socket nats.go had already closed,
// ended at that socket's retirement. The rows that read the epoch itself are in
// epoch_witness_test.go.

// errEpochShortWrite is the error of a write the rows make short (socketWriteShort): the write of
// a socket that broke part way, which nats.go answers by closing that socket and keeping it as its
// connection's socket (natsWriter.flush, nats.go v1.55.0:2392-2394).
var errEpochShortWrite = errors.New("bus test: the socket broke part way through the write")

// errEpochPendingFlushFailed is the error of the write the rows fail as nats.go flushes its pending
// buffer right after a reconnect's handshake (epochPendingFlushes): the one write of the
// reconnect's socket that fails while its handshake has succeeded.
var errEpochPendingFlushFailed = errors.New("bus test: the write of the pending buffer failed")

// epochClosedNow reports whether ch is closed, without waiting; a nil ch is never closed.
func epochClosedNow(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// epochAwaitStatus waits until conn reports want (nats.Conn.Status, which waits for nats.go's
// connection lock), naming what it waits for.
func epochAwaitStatus(t *testing.T, conn *nats.Conn, want nats.Status, what string) {
	t.Helper()
	testwait.Until(t, what, func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == want
	})
}

// epochAwaitReconnects waits until conn has counted at least want reconnects (Stats().Reconnects).
// nats.go counts one at each dial of a reconnect attempt that connects, before the handshake
// (doReconnect, nats.go v1.55.0:3578), so through a proxy that accepts each dial and closes it at
// once (testnats.Proxy.Cut) the count is how many accepted sockets have had a handshake to fail.
func epochAwaitReconnects(t *testing.T, conn *nats.Conn, want uint64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		got := conn.Stats().Reconnects
		return fmt.Sprintf("%d reconnect(s) counted, want %d", got, want), got >= want
	})
}

// epochPendingFlushes picks out, among the writes of the sockets it is shown, the write that
// flushes nats.go's pending buffer once a reconnect's handshake has succeeded, and fails it once
// armed. nats.go writes a reconnect's CONNECT and its PING each on its own (sendConnect,
// writeDirect), reports CONNECTED at the PONG, sends each subscription again straight to the
// socket, one write each (resendSubscriptions, writeDirect), and then writes its pending buffer in
// one write (flushReconnectPendingItems, nats.go v1.55.0:3597-3603), when the buffer holds anything.
// A row first has the buffer hold a PING (epochFlushWhileDown), so on a socket whose first write
// after the arm is a CONNECT, the first write after its PING that sends no subscription is the
// pending flush, and carries that PING. A failed flush leaves nats.go reporting RECONNECTING
// again in the same hold, and it closes no socket (:3603-3612).
type epochPendingFlushes struct {
	mu     sync.Mutex
	armed  bool
	target any
	stage  int
	// failed is closed once the armed flush has failed; odd is a write that came where the flush
	// was due and did not carry the PING, which fails the row's precondition.
	failed chan struct{}
	odd    string
}

func newEpochPendingFlushes() *epochPendingFlushes {
	return &epochPendingFlushes{failed: make(chan struct{})}
}

// arm has the pending flush of the next socket whose handshake succeeds fail.
func (p *epochPendingFlushes) arm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed, p.target, p.stage = true, nil, 0
}

// fails reports whether the write of b to socket is the armed pending flush, which then fails.
func (p *epochPendingFlushes) fails(socket any, b []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed {
		return false
	}
	switch {
	case bytes.HasPrefix(b, []byte("CONNECT ")):
		p.target, p.stage = socket, 1
	case socket != p.target:
	case p.stage == 1 && bytes.Equal(b, []byte("PING\r\n")):
		p.stage = 2
	case p.stage == 2 && (bytes.HasPrefix(b, []byte("SUB ")) || bytes.HasPrefix(b, []byte("UNSUB "))):
	case p.stage == 2:
		p.armed = false
		if !bytes.Contains(b, []byte("PING\r\n")) {
			p.odd = fmt.Sprintf("%q", b)
			return false
		}
		close(p.failed)
		return true
	}
	return false
}

// awaitFailed waits until the armed pending flush has failed, and fails the row when the write
// where it was due did not carry the PING the row left in the pending buffer.
func (p *epochPendingFlushes) awaitFailed(t *testing.T) {
	t.Helper()
	testwait.Until(t, "nats.go's flush of its pending buffer after a reconnect's handshake, to fail", func() (string, bool) {
		select {
		case <-p.failed:
			return "failed", true
		default:
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.odd != "" {
			t.Fatalf("the write after the reconnect's CONNECT, PING and subscriptions was %s, not the flush of a pending buffer holding the row's PING", p.odd)
		}
		return "not yet", false
	})
}

// epochFlushWhileDown flushes conn while it is down and waits for the flush to give up at its own
// timeout (FlushTimeout, heldBound): nats.go puts the flush's PING into its pending buffer
// (sendPing, appendBufs), where it stays until a reconnect's handshake succeeds and nats.go writes
// the buffer to the new socket, and the flush, its PONG never due, answers nats.ErrTimeout.
func epochFlushWhileDown(t *testing.T, conn *nats.Conn) {
	t.Helper()
	flushed := make(chan error, 1)
	go func() { flushed <- conn.FlushTimeout(heldBound) }()
	if err := testwait.Receive(t, "a flush made while the connection is down, to give up at its own timeout", flushed); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the flush made while the connection is down answered %v, want %v: its PING waits in the pending buffer", err, nats.ErrTimeout)
	}
}

// epochRequirePendingFlushFailed requires conn to read RECONNECTING once the armed pending flush
// has failed: nats.go reports it again in the hold in which its pending flush failed (nats.go
// v1.55.0:3603-3605), where a write the seam failed after a reconnect that succeeded would leave
// it CONNECTED. The status read waits for that hold.
func epochRequirePendingFlushFailed(t *testing.T, conn *nats.Conn) {
	t.Helper()
	if status := conn.Status(); status != nats.RECONNECTING {
		t.Fatalf("the connection read %v once the write after its reconnect's handshake failed, want %v: the failed write was not its pending flush", status, nats.RECONNECTING)
	}
}

// epochCountingDialer is a nats.CustomDialer of the row's own: it dials as nats.go's own dialer
// would, and counts the Close calls nats.go makes on each net.Conn it handed out, reading nothing
// else of nats.go's. A write it shows its pending flushes fails as epochPendingFlushes picks it.
type epochCountingDialer struct {
	flushes *epochPendingFlushes
	closes  atomic.Int64
}

func (d *epochCountingDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: connectTimeout}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &epochCountedConn{Conn: conn, dialer: d}, nil
}

// epochCountedConn is a net.Conn epochCountingDialer handed nats.go.
type epochCountedConn struct {
	net.Conn
	dialer *epochCountingDialer
}

func (c *epochCountedConn) Write(b []byte) (int, error) {
	if c.dialer.flushes.fails(c, b) {
		return 0, errEpochPendingFlushFailed
	}
	return c.Conn.Write(b)
}

func (c *epochCountedConn) Close() error {
	c.dialer.closes.Add(1)
	return c.Conn.Close()
}

// nats.go v1.55.0 closes a connection's socket only when it gives that socket up, and it gives up
// none on a reconnect attempt that fails short of a usable connection: an attempt whose dial was
// accepted and whose handshake then failed continues to the next attempt without closing its socket
// (doReconnect, nats.go v1.55.0:3581-3588), and so does an attempt whose handshake succeeded and
// whose flush of the pending buffer then failed (:3603-3612); the next attempt's dial overwrites the
// connection's socket. The loss epoch moves at each close of a socket of a bus connection
// (severableConn.notify), so a request a connection took while down is ended by none of those
// attempts and keeps nats.go's own refusal (C6, design R2-3, R11).
//
// The row reads that fact through a dialer of its own on a raw nats.go connection, which counts
// every Close nats.go makes on a socket it handed out and reads nothing else, so it builds on the
// code before the epoch as on the code after it. Through a handshake hold (testnats.HandshakeHold)
// it drives, in order: the drop of the established connection (a cut), which nats.go closes and the
// counter must count, the row's positive control that the counter sees a close; two attempts whose
// dial the cut proxy accepts and closes at once, failing their handshakes at the server's INFO,
// counted by nats.go's reconnect count, which counts each accepted dial before its handshake; one
// attempt whose CONNECT reached the server and whose answer the hold kept, ended by a cut; and one
// attempt whose handshake succeeded and whose flush of the pending buffer the dialer fails. A flush
// the row makes while the connection is down leaves its PING in that buffer, so nats.go writes the
// buffer after the handshake, past the subscription it sends again straight to the socket; the
// connection then reads RECONNECTING again, as nats.go reports in the hold where that flush failed.
// The row then cuts the link, as the broken socket of a failed write is broken for reads too, so
// the attempt's read loop ends and nats.go goes on. Then the connection reconnects, and the counter
// must still read the one close of the drop. A second drop of the established connection is
// counted, the positive control at the end. A nats.go that closed a failed attempt's socket fails
// the row at the count after the attempts.
func TestANonterminalFailedReconnectClosesNoSocket(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	dialer := &epochCountingDialer{flushes: newEpochPendingFlushes()}
	conn, err := nats.Connect(hold.URL(), nats.SetCustomDialer(dialer), nats.MaxReconnects(-1), nats.ReconnectWait(shortReconnectWait))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	if _, err := conn.Subscribe("epoch.failed-reconnect", func(*nats.Msg) {}); err != nil {
		t.Fatalf("subscribe, for a subscription nats.go sends again after each handshake: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	closes := func(want int64, what string) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			got := dialer.closes.Load()
			return fmt.Sprintf("%d close(s) counted", got), got >= want
		})
		if got := dialer.closes.Load(); got != want {
			t.Fatalf("%s: nats.go closed %d socket(s) of the connection, want %d", what, got, want)
		}
	}

	hold.Cut()
	closes(1, "the drop of the established connection, which nats.go closes (the counter's positive control)")
	before := conn.Stats().Reconnects
	epochAwaitReconnects(t, conn, before+2, "two reconnect attempts whose dial the cut proxy accepted and closed")

	hold.HoldReconnectUntilEnded(t, conn)
	hold.Cut()
	testnats.AwaitLockFree(t, conn)
	afterHeld := conn.Stats().Reconnects
	epochAwaitReconnects(t, conn, afterHeld+1, "an attempt after the one whose held handshake the cut ended")

	epochFlushWhileDown(t, conn)
	dialer.flushes.arm()
	hold.Release()
	hold.Restore()
	dialer.flushes.awaitFailed(t)
	epochRequirePendingFlushFailed(t, conn)
	hold.Cut()
	failedFlush := conn.Stats().Reconnects
	epochAwaitReconnects(t, conn, failedFlush+1, "an attempt after the one whose pending flush failed")
	hold.Restore()
	epochAwaitStatus(t, conn, nats.CONNECTED, "the connection to reconnect once the link is restored")

	if got := dialer.closes.Load(); got != 1 {
		t.Fatalf("nats.go closed %d socket(s) of the connection by the time it reconnected, want only the drop's 1: accepted-socket failed handshakes and a failed pending flush close no socket (nats.go v1.55.0:3581-3588, :3603-3612)", got)
	}

	hold.Cut()
	closes(2, "the second drop of the established connection, which nats.go closes (the counter's positive control at the end)")
	hold.Restore()
}

// A request nats.go takes into the buffer of a socket it has already closed, and its connection's
// read loop then retires, ends as lost with that connection, at the retirement, while the
// connection is still down. nats.go closes a socket whose write broke part way and keeps it as its
// connection's socket, reporting nothing (natsWriter.flush, nats.go v1.55.0:2392-2394): it goes on
// taking sends into its normal buffer, which nothing will write, until the read loop's processOpErr
// reports RECONNECTING, closes the same socket again and switches to its pending buffer
// (:3661-3670). The loss epoch moves at the first close and installs a fresh epoch that a request
// made in that interval loads; it moves again at the second close only because the epoch the
// socket's own first close installed is still the current one (severableConn.notify, design R3.2).
// Main ends such a request at the RECONNECTING report, through the life of a followed connection.
//
// The row warms the client's follower with one watched call, holds the beside watch of the next
// one (besideWatchBegins), makes one write of the established socket short with an error
// (socketWriteShort), and holds the read loop's failed read with the error in hand, before nats.go
// receives it (socketReadFails), so processOpErr cannot run. While held it starts a small real
// request through an unanswered relay (testnats.UnansweredRelay), and observes it accepted into
// nats.go's buffer through nats.go's own synchronized count of sent messages (Stats().OutMsgs), on
// its own goroutine, with the request's goroutine not returned. It lets the read go, observes
// RECONNECTING on a status listener of its own and the end of the life the call took, and lets the
// beside watch go. The call must answer ErrRequestLostWithConnection while the connection is still
// down, its context live. The client waits an hour between rounds of reconnect attempts
// (WithReconnectWait), so no attempt, and no report of one, comes while the row runs.
//
// It passes on main, whose watch, taken after the drop, follows the life the report ended
// (preservation), and on the epoch. It fails under the epoch with R2's once guard, which moves the
// epoch only at a socket's first close (mutation RM11): the epoch the request loaded stays open,
// the beside watch reads the connection down and follows nothing more, and the call waits out its
// own deadline. Not parallel: the socket seams are process-global (sever.go); the row filters them
// to the sockets of its own relay, and no other row runs while it does.
func TestARequestTakenIntoAClosedSocketsBufferEndsAtItsRetirement(t *testing.T) {
	// Not parallel: socketWriteShort and socketReadFails are process-global (sever.go).
	const stream = "EPOCH_RETIREMENT"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+stream)
	relayed, err := url.Parse(relay.URL())
	if err != nil {
		t.Fatalf("read the relay's URL: %v", err)
	}
	client, err := Connect([]string{relay.URL()}, answered(t, WithName(t.Name()), WithReconnectWait(time.Hour))...)
	if err != nil {
		t.Fatalf("connect through the unanswered relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	js := client.JS()

	if _, err := js.StreamInfo(stream, nats.Context(testwait.Context(t))); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the warming call of a stream that does not exist answered %v, want %v", err, nats.ErrStreamNotFound)
	}
	life := testwait.Until(t, "the client to follow its connection after one watched call", func() (<-chan struct{}, bool) {
		life := followedLife(conn)
		return life, life != nil
	})

	ours := func(c *severableConn) bool { return c.RemoteAddr().String() == relayed.Host }
	var writeArmed atomic.Bool
	var short atomic.Pointer[severableConn]
	written, readHeld := make(chan struct{}), make(chan struct{})
	releaseRead, releaseBeside := make(chan struct{}), make(chan struct{})
	releaseReadOnce, releaseBesideOnce := sync.OnceFunc(func() { close(releaseRead) }), sync.OnceFunc(func() { close(releaseBeside) })
	var heldOnce sync.Once
	shortWrite := func(c *severableConn, b []byte) (int, error, bool) {
		if !ours(c) || !writeArmed.CompareAndSwap(true, false) {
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
		if !held {
			return
		}
		close(readHeld)
		<-releaseRead
	}
	besideBegins := func() { <-releaseBeside }
	socketWriteShort.Store(&shortWrite)
	socketReadFails.Store(&readFails)
	client.besideWatchBegins.Store(&besideBegins)
	t.Cleanup(func() {
		socketWriteShort.Store(nil)
		socketReadFails.Store(nil)
		client.besideWatchBegins.Store(nil)
		releaseReadOnce()
		releaseBesideOnce()
	})

	writeArmed.Store(true)
	if err := conn.Publish("epoch.retirement.short", []byte("short")); err != nil {
		t.Fatalf("publish the write the seam makes short: %v", err)
	}
	testwait.Receive(t, "the established socket's write the seam makes short", written)
	testwait.Receive(t, "the read loop's failed read of the socket nats.go closed at the short write, held before nats.go sees it", readHeld)

	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	t.Cleanup(cancel)
	sent := conn.Stats().OutMsgs
	relay.Arm(1)
	answers := make(chan error, 1)
	go func() {
		_, err := js.StreamInfo(stream, nats.Context(ctx))
		answers <- err
	}()
	taken := testwait.Until(t, "nats.go to take the request into the closed socket's buffer (Stats().OutMsgs)", func() (uint64, bool) {
		got := conn.Stats().OutMsgs
		return got, got > sent
	})
	if taken != sent+1 {
		t.Fatalf("nats.go counted %d messages sent once the request was taken, want %d: one, the request's", taken, sent+1)
	}
	select {
	case err := <-answers:
		t.Fatalf("the request answered %v before the read loop retired the socket its bytes went into", err)
	default:
	}

	reports := conn.StatusChanged(nats.RECONNECTING)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	releaseReadOnce()
	testwait.Receive(t, "RECONNECTING, reported as the read loop retires the socket", reports)
	testwait.Receive(t, "the end of the life the call took, at the RECONNECTING report", life)
	releaseBesideOnce()

	var got error
	if !testwait.Until(t, "the request's answer, the loss at the socket's retirement, or the end of its own deadline", func() (bool, bool) {
		select {
		case got = <-answers:
			return true, true
		default:
		}
		return false, ctx.Err() != nil
	}) {
		got = testwait.Receive(t, "the request's answer once its own deadline ended", answers)
		t.Fatalf("the request taken into the closed socket's buffer answered nothing while the connection stayed down until its own deadline ended (%v); want %v at the socket's retirement", got, ErrRequestLostWithConnection)
	}
	if ctx.Err() != nil || !errors.Is(got, ErrRequestLostWithConnection) {
		t.Fatalf("the request taken into the closed socket's buffer answered %v (its own deadline ended: %t); want %v at the socket's retirement, its deadline live", got, ctx.Err() != nil, ErrRequestLostWithConnection)
	}
	if status := conn.Status(); status != nats.RECONNECTING {
		t.Fatalf("the connection read %v once the request answered, want %v: the loss must come while it is still down", status, nats.RECONNECTING)
	}
	if relayedSends := relay.Sent(); relayedSends != 0 {
		t.Fatalf("the relay counted %d sends of the request, want none: its bytes went into the closed socket's buffer, which nothing writes", relayedSends)
	}
}
