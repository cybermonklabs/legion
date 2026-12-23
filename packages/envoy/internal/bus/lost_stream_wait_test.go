package bus

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

// If this test fails because it is brittle, delete it.
func TestAStreamWaitWhoseConnectionDropsReadsAgainOnlyOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	reads := &lossCountingReads{JetStreamContext: client.JS()}
	var back atomic.Bool
	firstAnswer := make(chan struct{})
	var once sync.Once
	waits := clocktest.New(time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	ctx = startReads(ctx, waits)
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

	reconnectCap := waits.Now().Add(RequestTimeout)
	hold.Cut()
	testwait.Until(t, "the client to read its connection down through the cut hold (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	if lost := testwait.Until(t, "the wait's wait for the reconnect to arm its cap on the wait's clock (the last read is the count of reads that answered the loss)", func() (int32, bool) {
		lost := reads.lost.Load()
		return lost, lost > 1 || slices.ContainsFunc(waits.Armed(), reconnectCap.Equal)
	}); lost > 1 {
		t.Fatalf("%d reads of the stream answered the connection's loss before the wait waited for the reconnect: it read again while the connection was down", lost)
	}
	back.Store(true)
	hold.Restore()

	if err := testwait.Receive(t, "the end of the wait once the connection was back", waited); err != nil {
		t.Fatalf("the wait answered %v once the connection was back, want nil", err)
	}
	if lost := reads.lost.Load(); lost != 1 {
		t.Fatalf("%d reads of the stream answered the connection's loss, want 1: the read the cut cut off or the first made after it, and none again until the connection was back", lost)
	}
}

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
			ctx, cancel := hangGuard(withWaitClock(t.Context(), fake), startHangGuard)
			defer cancel()
			ctx = withReadLimit(ctx)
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

func landedReads(t *testing.T, reads *reconnectingStreamReads, what string, want int32) int32 {
	t.Helper()
	return testwait.Until(t, what, func() (int32, bool) {
		got := reads.reads.Load()
		return got, got >= want
	})
}
