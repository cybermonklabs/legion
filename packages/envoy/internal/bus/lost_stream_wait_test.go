package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lossCountingReads counts a stream read lost with its connection (ErrRequestLostWithConnection)
// or refused while it reconnects (ErrReconnecting). The count is atomic because a read the wait
// abandons at its limit runs on beside the next one.
type lossCountingReads struct {
	nats.JetStreamContext
	lost atomic.Int32
}

func (r *lossCountingReads) connection() *nats.Conn { return streamConn(r.JetStreamContext) }

func (r *lossCountingReads) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := r.JetStreamContext.StreamInfo(stream, opts...)
	if errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting) {
		r.lost.Add(1)
	}
	return info, err
}

// outage is how long the row below keeps the connection down: forty pauses of a wait on a stream
// (bucketAppliedInterval), so a wait that read again after each pause would read about forty times
// in it, and still ten times on a box that ran each pause four times late.
const outage = 40 * bucketAppliedInterval

// A start's wait on a stream whose connection drops waits for the client to be connected again
// before it reads again (awaitStreamReconnect), as sentAgain does before it sends again, and goes
// on once the bus is back. A read made while the connection is down fails at once, unsent
// (ErrReconnecting), so a wait that only paused between reads would read every
// bucketAppliedInterval for the whole outage. The row cuts the connection under a
// wait still short of its fact, keeps it down for outage, and counts the reads that answered the
// loss: one, the read the cut cut off or the first made after it, and two if the reconnect took
// longer than awaitStreamReconnect's RequestTimeout, where a wait with no reconnect wait reads about forty
// times. It requires at least one such read, so a cut that reached no read fails the row rather
// than passing it on nothing.
//
// The control is this row with awaitStream's awaitStreamReconnect call taken out: the wait reads again
// every bucketAppliedInterval while the connection is down, and the row fails on the count.
func TestAStreamWaitWhoseConnectionDropsReadsAgainOnlyOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	reads := &lossCountingReads{JetStreamContext: client.JS()}
	var back atomic.Bool
	firstAnswer := make(chan struct{})
	var once sync.Once
	// No shared wait: the parent of ownWait, the stream wait's own deadline before the give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	waited := make(chan error, 1)
	go func() {
		waited <- awaitStream(ctx, client.logger, reads, afterOpen, Stream, "the connection was not back", "the row's wait on the stream is short, waiting", func(*nats.StreamInfo) string {
			once.Do(func() { close(firstAnswer) })
			if back.Load() {
				return ""
			}
			return "the connection has not dropped and come back yet"
		})
	}()
	testwait.Until(t, "a read of the wait to be answered", func() (struct{}, bool) {
		select {
		case <-firstAnswer:
			return struct{}{}, true
		case err := <-waited:
			t.Fatalf("the wait answered %v before any read of it was answered", err)
		default:
		}
		return struct{}{}, false
	})

	hold.Cut()
	testwait.Until(t, "the client to read its connection down through the cut hold (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	// The outage's span is the row's subject, not a wait for a fact: the row counts the reads the
	// wait makes while the connection is down for that span (forty of its pauses), so it holds the
	// connection down for it on the real clock.
	time.Sleep(outage)
	back.Store(true)
	hold.Restore()

	if err := testwait.Receive(t, "the end of the wait once the connection was back", waited); err != nil {
		t.Fatalf("the wait answered %v once the connection was back, want nil", err)
	}
	lost := reads.lost.Load()
	t.Logf("%d reads of the stream answered the connection's loss in an outage of %s", lost, outage)
	switch {
	case lost == 0:
		t.Fatal("no read answered the connection's loss: the cut reached no read, so the row shows nothing")
	case lost > 2:
		t.Fatalf("%d reads answered the connection's loss in an outage of %s, want 1, or 2 after a reconnect slower than %s: the wait read again every %s while the connection was down",
			lost, outage, RequestTimeout, bucketAppliedInterval)
	}
}

// A read the connection's loss cut off, or one refused while the connection was reconnecting, says
// nothing of how long the server takes to answer, so it leaves its run's read limit as it was
// (limitedRead): neither doubling it as an unanswered read does nor resetting an elevated limit as
// a fast server answer does. Doubled at each lost read, the limit would reach RequestTimeout after
// four of them, and a read the server lost on the new connection would then cost ten seconds rather
// than firstReadLimit; reset on ErrReconnecting, a limit already raised for a slow server would
// drop back to firstReadLimit.
//
// The control row is a read the server left unanswered (nats.ErrTimeout): it doubles the limit, so
// the test reads the change it rules out for connection loss and reconnect refusal.
func TestAReadTheConnectionsLossCutOffLeavesTheReadLimitAsItWas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		priorLost bool
		err       error
		want      time.Duration
	}{
		{"a read the loss cut off", false, ErrRequestLostWithConnection, firstReadLimit},
		{"a read the loss cut off, as the bus answers it", false, &connectionLost{}, firstReadLimit},
		{"a read made while the connection was down", true, ErrRequestLostWithConnection, 2 * firstReadLimit},
		{"a read made while the connection was down and so not sent, as the bus answers it", false, &connectionLost{unsent: true}, firstReadLimit},
		{"a read refused while the connection was reconnecting", true, ErrReconnecting, 2 * firstReadLimit},
		{"a read the server left unanswered, the control", false, nats.ErrTimeout, 2 * firstReadLimit},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// No shared wait: the row's own read answers at once and sends nothing.
			ctx := startReads(t.Context(), clocktest.New(time.Now()))
			limit := readLimitOf(ctx)
			if row.priorLost {
				limit.lost()
			}
			_, _, answered, err := limitedRead(ctx, limit, func() (*nats.StreamInfo, error) { return nil, row.err })
			if !answered || !errors.Is(err, row.err) {
				t.Fatalf("the read answered %v (answered %t), want %v", err, answered, row.err)
			}
			if limit.limit != row.want {
				t.Fatalf("the read limit after a read that answered %v is %s, want %s", row.err, limit.limit, row.want)
			}
		})
	}
}

// reconnectingStreamReads answers either kind of reconnect error while its real connection is
// down, and an answered read once that connection is back. Embedding namedRequests keeps the
// connection available through the same wrapper chain as a start's JetStream context.
type reconnectingStreamReads struct {
	namedRequests
	err   error
	reads atomic.Int32
}

func (r *reconnectingStreamReads) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	r.reads.Add(1)
	if !r.conn.IsConnected() {
		return nil, r.err
	}
	return servingStreamInfo(stream), nil
}

// A reconnect wait's RequestTimeout cap ends that wait, not the start. Each row keeps a real
// connection down past the first cap on the client's fake clock, observes a second read and a
// second reconnect wait, then restores it before the caller's context or hang guard ends. A read
// whose watch answers the connection's loss before the read itself runs is abandoned and runs on
// (boundedBeside), so it can reach reads only after the wait has armed its next cap: each count is
// read once the read it counts has landed (landedReads), not at that arm.
func TestAStreamWaitWhoseReconnectExceedsItsCapKeepsWaiting(t *testing.T) {
	t.Parallel()
	for _, loss := range []bool{false, true} {
		name := "a read refused while reconnecting"
		if loss {
			name = "a read lost with its connection"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			client, proxy := proxiedClient(t, WithReconnectWait(time.Millisecond))
			proxy.Cut()
			testwait.Until(t, "nats.go to read its connection down", func() (bool, bool) {
				connected := client.Connection().IsConnected()
				return connected, !connected
			})
			var readError = ErrReconnecting
			if loss {
				readError = &connectionLost{client: client}
			}
			reads := &reconnectingStreamReads{
				namedRequests: namedRequests{conn: client.Connection()},
				err:           readError,
			}
			// No shared wait: the parent of the guard on the row's fake clock, which the row moves.
			ctx, cancel := hangGuard(withWaitClock(t.Context(), fake), startHangGuard)
			defer cancel()
			ctx = withReadLimit(ctx)
			// The wait's clock is separate from the client's: the connection's life check also
			// arms a RequestTimeout-sized timer, which cannot establish this wait's cap.
			js := requestsUnder(ctx, readsRefusals(client.Connection(), reads))
			waited := make(chan error, 1)
			go func() {
				waited <- awaitStream(ctx, captureLogs().logger, js, afterOpen, Stream,
					"the connection was not back", "the row is waiting for its reconnect", func(*nats.StreamInfo) string { return "" })
			}()

			firstCap := start.Add(RequestTimeout)
			fake.AwaitArmedAt(t, "the first reconnect wait's cap on the wait's clock", firstCap)
			if got := landedReads(t, reads, "the wait's first read", 1); got != 1 {
				t.Fatalf("the wait made %d reads before its first reconnect cap, want 1", got)
			}
			fake.Set(firstCap)
			secondCap := firstCap.Add(RequestTimeout)
			fake.AwaitArmedAt(t, "a second reconnect wait after the first cap ended", secondCap)
			if got := landedReads(t, reads, "the wait's second read", 2); got != 2 {
				t.Fatalf("the wait made %d reads once its first reconnect cap ended, want 2", got)
			}
			fake.Set(secondCap.Add(-time.Nanosecond))
			select {
			case err := <-waited:
				t.Fatalf("the stream wait ended with %v while its reconnect was still pending", err)
			default:
			}
			proxy.Restore()
			if err := testwait.Receive(t, "the stream wait to succeed after a reconnect past its first cap", waited); err != nil {
				t.Fatalf("the stream wait answered %v after its reconnect, want nil", err)
			}
			if got := reads.reads.Load(); got != 3 {
				t.Fatalf("the wait made %d reads in all, want 3", got)
			}
			if err := ctx.Err(); err != nil {
				t.Fatalf("the caller's context ended before the stream wait succeeded: %v", err)
			}
		})
	}
}

// landedReads waits until reads holds the wait's want-th read, and returns the count then.
func landedReads(t *testing.T, reads *reconnectingStreamReads, what string, want int32) int32 {
	t.Helper()
	return testwait.Until(t, what, func() (int32, bool) {
		got := reads.reads.Load()
		return got, got >= want
	})
}
