package bus

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The one Publish below really writes under nats.go's connection lock. Its wrapper records the
// requested deadline without installing it, so neither setup nor scheduling races the short
// deadline. Before installation, the relay's reader is acknowledged stopped, this exact socket
// has pending bytes and a zero-window persist timer, and one retained dump pairs the publisher's
// underlying FD.Write with the closer's connection-lock wait. That is permanent backpressure,
// not just a parked-write snapshot. Only then does the row install exactly the recorded deadline.
// It keeps the real raw-write and Publish errors, the socket's false-to-true failed-write record,
// Close's return and the closed connection. Premature completion fails; there is no retry.
func TestAClientWithAWriteDeadlineClosesWithinItWhileAWriteIsFrozen(t *testing.T) {
	t.Parallel()
	t.Run("attempt-1", func(t *testing.T) {
		testnats.RequireSocketQueues(t)
		const deadline = 100 * time.Millisecond
		// Capture all test-derived fixture values and register teardown before the factory escapes.
		ctx := testwait.Context(t)
		giveUp, bounded := testwait.GiveUpAt(t)
		guard := frozenWriteGuard{giveUp: giveUp, bounded: bounded}
		// Context reports native socket time, with no deadline under -timeout 0.
		setupDeadline, _ := ctx.Deadline()
		conns := &frozenWriteConns{setupDeadline: setupDeadline}
		options := answered(t, WithName(t.Name()), WithWriteDeadline(deadline),
			WithConnectTimeout(UntilGiveUp(t)), withDialedConn(conns.wrap))
		target := testnats.URL(t)
		var client *Client
		var relay *frozenWriteRelay
		var workers sync.WaitGroup
		t.Cleanup(func() {
			// Stop recovery before releasing actual I/O, then join both workers on every outcome.
			// Cleanup runs only after the positive assertions, or after the row has already failed.
			if client != nil {
				client.stop()
			}
			conns.close()
			if relay != nil {
				relay.close()
			}
			workers.Wait()
			if client != nil {
				client.Close()
			}
		})
		var err error
		relay, err = newFrozenWriteRelay(ctx, target)
		if err != nil {
			t.Fatalf("start the frozen-write relay: %v", err)
		}
		client, err = ConnectOwningStream([]string{relay.url}, options...)
		if err != nil {
			t.Fatalf("connect through the frozen-write relay: %v", err)
		}
		conn := client.Connection()
		if got := conn.Opts.FlusherTimeout; got != deadline {
			t.Fatalf("Opts.FlusherTimeout = %s, want %s from WithWriteDeadline", got, deadline)
		}
		flushCtx, releaseFlush := clock.WithShownDeadline(ctx)
		defer releaseFlush()
		if err := conn.FlushWithContext(flushCtx); err != nil {
			t.Fatalf("flush setup before selecting the frozen write: %v", err)
		}
		guard.requireLive(t)
		socket := writeDeadlineSocket(t, conn)
		wrapped, ok := socket.Conn.(*frozenWriteConn)
		if !ok {
			t.Fatalf("the actual client's connection wraps %T, want *frozenWriteConn", socket.Conn)
		}
		tcp, ok := socket.socket.(*net.TCPConn)
		if !ok || wrapped.Conn != tcp {
			t.Fatalf("the target wrapper holds %T over socket %T, want the same raw *net.TCPConn", wrapped.Conn, socket.socket)
		}
		if socketWriteFailed(socket) {
			t.Fatal("the actual client's socket recorded a failed setup write")
		}
		if err := tcp.SetWriteBuffer(1); err != nil {
			t.Fatalf("stage the target socket's small send buffer: %v", err)
		}
		local := tcp.LocalAddr().String()
		parked, ok := relay.freeze(local)
		if !ok {
			t.Fatalf("the relay has no connection for the actual client's socket at %s", local)
		}
		// A complete small operation wakes a reader already inside Read. Its next iteration
		// acknowledges the gate before the target's first byte can be written.
		if err := conn.Publish("bus.write-deadline.wake", []byte{0}); err != nil {
			t.Fatalf("wake the selected relay reader: %v", err)
		}
		awaitWritten(t, conn, "the relay-reader wakeup")
		testwait.Receive(t, "the actual client's relay reader to acknowledge its read gate", parked)
		guard.requireLive(t)

		payload := make([]byte, min(conn.MaxPayload(), 1<<20))
		subject := nats.NewInbox()
		operation := &frozenWriteOperation{
			frame:     []byte(fmt.Sprintf("PUB %s %d\r\n", subject, len(payload))),
			entered:   make(chan struct{}),
			rawResult: make(chan frozenWriteResult, 1),
		}
		if err := wrapped.arm(operation); err != nil {
			t.Fatalf("clear the target socket's setup deadlines before arming: %v", err)
		}
		t.Logf("frozen-write stack witnesses: Go %s; github.com/nats-io/nats.go %s; connection %p; socket %s -> %s; PUB %s",
			runtime.Version(), nats.Version, conn, tcp.LocalAddr(), tcp.RemoteAddr(), subject)
		publisherID := make(chan uint64, 1)
		published := make(chan error, 1)
		var publishReturned, closeReturned atomic.Bool
		workers.Add(1)
		go func() {
			defer workers.Done()
			id := goroutinetest.ID()
			operation.publisher.Store(id)
			publisherID <- id
			err := conn.Publish(subject, payload)
			publishReturned.Store(true)
			published <- err
		}()
		publisher := testwait.Receive(t, "the target publisher's goroutine identity", publisherID)
		guard.requireLive(t)
		requireUnfinished := func() {
			guard.requireLive(t)
			if operation.rawReturned.Load() || publishReturned.Load() {
				t.Fatal("the selected target write or its Publish completed before controlled deadline installation; the fixture is invalid")
			}
			if closeReturned.Load() {
				t.Fatal("Close completed before controlled deadline installation instead of waiting behind the selected write")
			}
		}
		testwait.Until(t, "the identified target PUB to enter the actual client's socket Write", func() (frozenWriteObservation, bool) {
			guard.requireLive(t)
			select {
			case <-operation.entered:
				observation := wrapped.observe()
				if observation.requested.IsZero() || observation.requestedBy != publisher {
					t.Fatal("the identified target write entered with no write deadline request from its publisher; SetWriteDeadline did not reach the wrapper")
				}
				if observation.clearErr != nil {
					t.Fatalf("clear the target's socket deadline before its underlying Write: %v", observation.clearErr)
				}
				requireUnfinished()
				return observation, true
			default:
				requireUnfinished()
				return wrapped.observe(), false
			}
		})
		requested := wrapped.observe().requested
		t.Logf("target publisher %d requested exactly %s (%v); underlying Write began with no socket deadline",
			publisher, requested.Format(time.RFC3339Nano), requested)
		testwait.Until(t, "the identified publisher to park in underlying TCP FD.Write, not a fixture gate", func() (string, bool) {
			requireUnfinished()
			trace := traceOf(goroutinetest.Traces(), publisher)
			return trace, frozenPublisherInWrite(trace)
		})

		closerID := make(chan uint64, 1)
		closed := make(chan struct{})
		workers.Add(1)
		go func() {
			defer workers.Done()
			closerID <- goroutinetest.ID()
			client.Close()
			closeReturned.Store(true)
			close(closed)
		}()
		closer := testwait.Receive(t, "the closer's goroutine identity", closerID)
		guard.requireLive(t)
		certificate := testwait.Until(t, "permanent backpressure on the exact target socket paired with Close's NATS close-lock wait", func() (string, bool) {
			requireUnfinished()
			before := traceOf(goroutinetest.Traces(), publisher)
			if !frozenPublisherInWrite(before) {
				return before, false
			}
			select {
			case <-parked:
			default:
				t.Fatal("the selected relay reader has not acknowledged its read gate")
			}
			account, err := frozenWriteSocketAccount(tcp)
			if err != nil {
				t.Fatalf("read permanent-backpressure evidence for the exact target socket: %v", err)
			}
			// Both identified workers below come from ONE retained dump after the kernel account.
			// The monotonic unfinished checks and publisher stacks bracket that account, as in
			// testnats.stalledForGood, but for this one caller's one write and this exact tuple.
			traces := goroutinetest.Traces()
			publisherTrace, closerTrace := traceOf(traces, publisher), traceOf(traces, closer)
			requireUnfinished()
			_, waiting := waitsForConnLock(traces, closer)
			paired := frozenPublisherInWrite(publisherTrace) && waiting && frozenCloserInClose(closerTrace)
			reading := fmt.Sprintf("Go %s; nats.go %s; socket %s -> %s; found=%t tx_queue=%d tr=%s\n/proc/net/tcp: %s\npublisher:\n%s\ncloser:\n%s",
				runtime.Version(), nats.Version, tcp.LocalAddr(), tcp.RemoteAddr(), account.found, account.sendQueue, account.timer, account.line, publisherTrace, closerTrace)
			if paired && (!account.found || account.sendQueue == 0) {
				t.Fatalf("the paired workers stayed parked but the exact target socket has no pending-byte evidence: %s", reading)
			}
			return reading, paired && account.found && account.sendQueue > 0 && account.timer == "04"
		})
		t.Logf("permanent frozen-write certificate:\n%s", certificate)
		requireUnfinished()
		if socketWriteFailed(socket) {
			t.Fatal("the selected socket recorded a failed write before controlled deadline installation")
		}

		wrapped.install() // The sole controlled installation; omission must reach the shared give-up.
		if installation := wrapped.observe().install; installation.returned && installation.err != nil {
			t.Fatalf("install the target's exact requested deadline on the underlying socket: %v", installation.err)
		}
		raw := testwait.Receive(t, "the selected underlying TCP Write's real deadline result", operation.rawResult)
		guard.requireLive(t)
		publishErr := testwait.Receive(t, "the owner Publish caller's real deadline result", published)
		guard.requireLive(t)
		installation := wrapped.observe().install
		if !installation.called || !installation.returned || installation.err != nil || !installation.deadline.Equal(requested) {
			t.Fatalf("the underlying exact-deadline setter did not return successfully: %+v; requested %v", installation, requested)
		}
		t.Logf("underlying deadline setter returned %v for %v; target TCP Write returned n=%d err=%v; Publish returned %v",
			installation.err, installation.deadline, raw.n, raw.err, publishErr)
		if !errors.Is(raw.err, os.ErrDeadlineExceeded) {
			t.Fatalf("the selected underlying TCP Write returned n=%d err=%v, want %v", raw.n, raw.err, os.ErrDeadlineExceeded)
		}
		if !errors.Is(publishErr, os.ErrDeadlineExceeded) {
			t.Fatalf("publish on the frozen link returned %v, want %v", publishErr, os.ErrDeadlineExceeded)
		}
		if !socketWriteFailed(socket) {
			t.Fatal("the attributable target deadline error did not change the socket's failed-write record from false to true")
		}
		testwait.Receive(t, "Close after the attributable frozen write ends", closed)
		guard.requireLive(t)
		if !conn.IsClosed() {
			t.Fatal("Close returned, but the connection has not closed")
		}
		if !socketWriteFailed(socket) {
			t.Fatal("Close returned, but the frozen socket did not retain its failed-write record")
		}
		guard.requireLive(t)
	})
}

// frozenWriteGuard adds no bound: every positive reading must precede the existing shared
// give-up, even when testwait accepts a ready result beside its expiry. Setup's deadline and
// teardown can therefore never supply a passing target result.
type frozenWriteGuard struct {
	giveUp  time.Time
	bounded bool
}

func (g frozenWriteGuard) requireLive(t *testing.T) {
	t.Helper()
	if g.bounded && !testwait.Now().Before(g.giveUp) {
		t.Fatal("the frozen-write fixture reached the shared give-up; no result at that boundary can prove the target deadline")
	}
}

func frozenPublisherInWrite(trace string) bool {
	return goroutineState(trace) == "IO wait" &&
		strings.Contains(trace, "internal/poll.(*FD).Write(") &&
		strings.Contains(trace, "net.(*netFD).Write(") &&
		strings.Contains(trace, ".(*frozenWriteConn).Write(") &&
		strings.Contains(trace, ".(*Conn).publish(")
}

// NATS v1.55.0 Close first takes Conn.mu in wsClose, even on plain TCP, then in close. The row's
// identified closer calls only this captured client's Close; that client still owns the target
// connection, whose publisher holds the lock. Neither a queue count nor a held-lock bit is used.
func frozenCloserInClose(trace string) bool {
	return strings.Contains(trace, "/internal/bus.(*Client).Close(") &&
		strings.Contains(trace, ".(*Conn).Close(") &&
		(strings.Contains(trace, ".(*Conn).wsClose(") || strings.Contains(trace, ".(*Conn).close("))
}

// writeDeadlineSocket keeps the actual connection's socket, not the first or last dial: probes
// and discarded replacements may still have live weak references. LocalAddr is captured before
// the write begins, while nats.go's connection lock is available.
func writeDeadlineSocket(t *testing.T, conn *nats.Conn) *severableConn {
	t.Helper()
	local := conn.LocalAddr()
	dialer, ok := conn.Opts.CustomDialer.(*severableDialer)
	if !ok {
		t.Fatalf("the connection uses %T, want a *severableDialer", conn.Opts.CustomDialer)
	}
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	var socket *severableConn
	for _, ref := range dialer.open {
		if live := ref.Value(); live != nil && live.socket.LocalAddr().String() == local {
			if socket != nil {
				t.Fatalf("more than one live socket matches the actual client's address %s", local)
			}
			socket = live
		}
	}
	if socket == nil {
		t.Fatalf("the dialer has no live socket for the actual client's address %s", local)
	}
	return socket
}

// socketWriteFailed reads the socket's failed-write record without waiting for the NATS lock.
func socketWriteFailed(socket *severableConn) bool {
	socket.mu.Lock()
	defer socket.mu.Unlock()
	return socket.writeFailed
}
