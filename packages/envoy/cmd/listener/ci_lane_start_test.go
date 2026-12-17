package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// ciStreamInfoSubject is the read the listener's start makes of ENVOY_CI_EVENTS.
const ciStreamInfoSubject = "$JS.API.STREAM.INFO." + ciLaneStreamName

// failingReads answers the first `failures` reads of ENVOY_CI_EVENTS with answer and passes every
// other request, and every later read, to the hub; reads counts every read of the stream.
type failingReads struct {
	reconcile.Requester
	failures int32
	answer   func() (*natsgo.Msg, error)
	reads    atomic.Int32
}

func (f *failingReads) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if subject == ciStreamInfoSubject && f.reads.Add(1) <= f.failures {
		return f.answer()
	}
	return f.Requester.RequestWithContext(ctx, subject, data)
}

// errorAnswer is a JetStream API answer holding the error of status code and error code errCode.
func errorAnswer(code int, errCode uint16, description string) func() (*natsgo.Msg, error) {
	return func() (*natsgo.Msg, error) {
		return &natsgo.Msg{Subject: ciStreamInfoSubject, Data: fmt.Appendf(nil, `{"error":{"code":%d,"err_code":%d,"description":%q}}`, code, errCode, description)}, nil
	}
}

// A first read of ENVOY_CI_EVENTS that draws no answer within its bound, as during an election of
// the stream's leader, or the answer "temporarily unavailable", does not end the listener's start:
// the start reads again, and creates the stream once the hub answers.
func TestTheCILaneStartReadsAgainAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
	}{
		{"no answer within the read's bound", func() (*natsgo.Msg, error) { return nil, context.DeadlineExceeded }},
		{"no responders", func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders }},
		{"temporarily unavailable", errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			reads := &failingReads{Requester: hub.conn, failures: 2, answer: row.answer}
			if err := ensureCIEventsStream(context.Background(), reads, 2*time.Minute, logging.New("test")); err != nil {
				t.Fatalf("the start after %d failed reads = %v, want the stream made", reads.failures, err)
			}
			if got := reads.reads.Load(); got <= reads.failures {
				t.Fatalf("the start read the stream %d times, want a read after the %d that failed", got, reads.failures)
			}
			if streamAbsent(t, hub.js, ciLaneStreamName) {
				t.Fatalf("the start made no %s", ciLaneStreamName)
			}
		})
	}
}

// A read of ENVOY_CI_EVENTS that the hub refuses ends the start at once, naming the refusal, with
// no second read: a call the grant denies, and an error answer other than "temporarily
// unavailable".
func TestTheCILaneStartEndsAtOnceOnARefusedRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, names string
		answer      func() (*natsgo.Msg, error)
	}{
		{"denied by the grant", ciStreamInfoSubject, func() (*natsgo.Msg, error) {
			return nil, fmt.Errorf("%w: publish to %s", bus.ErrPublishDenied, ciStreamInfoSubject)
		}},
		{"an error answer", "insufficient resources", errorAnswer(503, 10023, "insufficient resources")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			reads := &failingReads{Requester: hub.conn, failures: 1 << 30, answer: row.answer}
			began := time.Now()
			err := ensureCIEventsStream(context.Background(), reads, 2*time.Minute, logging.New("test"))
			if err == nil || !strings.Contains(err.Error(), row.names) {
				t.Fatalf("the start after a refused read = %v, want an error naming %q", err, row.names)
			}
			if got := reads.reads.Load(); got != 1 || time.Since(began) > 30*time.Second {
				t.Fatalf("the start read the stream %d times over %s, want one read and an end at once", got, time.Since(began))
			}
		})
	}
}

// A hub that never answers a read of ENVOY_CI_EVENTS ends the start at the start's hang guard,
// naming the last failure.
func TestTheCILaneStartEndsAtItsHangGuard(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	reads := &failingReads{Requester: hub.conn, failures: 1 << 30, answer: func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders }}
	err := ensureCIEventsStream(context.Background(), reads, 3*time.Second, logging.New("test"))
	if !errors.Is(err, natsgo.ErrNoResponders) || reads.reads.Load() < 2 {
		t.Fatalf("the start against a hub that never answers = %v after %d reads, want the last failure after more than one read", err, reads.reads.Load())
	}
}
