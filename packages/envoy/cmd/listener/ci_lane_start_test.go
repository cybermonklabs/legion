package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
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
// the stream's leader, or the answer "temporarily unavailable", or "no suitable peers", as while
// one of the hub's servers restarts, does not end the listener's start: the start reads again, and
// creates the stream once the hub answers.
func TestTheCILaneStartReadsAgainAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
	}{
		{"no answer within the read's bound", func() (*natsgo.Msg, error) { return nil, context.DeadlineExceeded }},
		{"no responders", func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders }},
		{"temporarily unavailable", errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable")},
		{"no suitable peers", errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement")},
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
// unavailable" and "no suitable peers".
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

func TestTheCILaneStartEndsAtItsHangGuard(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, names string
		answer      func() (*natsgo.Msg, error)
	}{
		{"no responders", natsgo.ErrNoResponders.Error(), func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders }},
		{"no suitable peers", "no suitable peers for placement", errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			reads := &failingReads{Requester: hub.conn, failures: 1 << 30, answer: row.answer}
			err := ensureCIEventsStream(context.Background(), reads, 3*time.Second, logging.New("test"))
			if err == nil || !strings.Contains(err.Error(), row.names) || !strings.Contains(err.Error(), "hang guard") || reads.reads.Load() < 2 {
				t.Fatalf("the start against a hub that answers %s to every read = %v after %d reads, want the last failure at the hang guard after more than one read", row.name, err, reads.reads.Load())
			}
		})
	}
}

// A lagging member answers "not found" for a stream the hub holds, both before the create the hub
// refuses as existing and after it.
func TestTheCILaneStartReadsAgainWhenTheReadAfterACreateStillFindsNothing(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	differing := ciEventsRow(t).Config()
	differing.MaxBytes = 1 << 30
	testnats.CreateStreamOn(t, hub.conn, differing)
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	reads := &failingReads{Requester: hub.conn, failures: 2, answer: errorAnswer(404, 10059, "stream not found")}
	if err := ensureCIEventsStream(context.Background(), reads, 2*time.Minute, logging.New("test")); err != nil {
		t.Fatalf("the start after two \"not found\" reads of a held stream = %v, want it to read again and use the held stream", err)
	}
	if got := reads.reads.Load(); got <= reads.failures {
		t.Fatalf("the start read the stream %d times, want a read after the %d that found nothing", got, reads.failures)
	}
	info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != 1<<30 {
		t.Fatalf("the stream after the start is %+v (%v), want the held byte limit %d", info, err, 1<<30)
	}
}

// lostDurableCreate passes every request to the hub, and answers the first create of ClickHouse's
// durable, once the hub has answered it, with the loss of the request's connection after its send
// (bus.ErrRequestLostWithConnection, not unsent), as a drop that cut the reply off does.
type lostDurableCreate struct {
	reconcile.Requester
	lost atomic.Int32
}

func (l *lostDurableCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	msg, err := l.Requester.RequestWithContext(ctx, subject, data)
	create := "$JS.API.CONSUMER.CREATE." + ciLaneStreamName + "." + clickHouseDurable
	if err == nil && (subject == create || strings.HasPrefix(subject, create+".")) && l.lost.Add(1) == 1 {
		return nil, fmt.Errorf("bus: request to %q: %w", subject, bus.ErrRequestLostWithConnection)
	}
	return msg, err
}

// A create of ClickHouse's durable whose answer the drop of its connection lost, which the hub
// carried out, is logged as made, once, when the next attempt finds the durable as its row declares
// it: without that line the start, which made it, would log nothing for it.
func TestTheCILaneStartLogsAsMadeADurableWhoseCreateAnswerWasLost(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	conn := &lostDurableCreate{Requester: hub.conn}
	var output bytes.Buffer
	if err := ensureCIEventsStream(context.Background(), conn, 2*time.Minute, logging.NewWithWriter("test", &output)); err != nil {
		t.Fatalf("the start whose durable create's answer was lost = %v, want the stream and the durable made", err)
	}
	if conn.lost.Load() != 1 {
		t.Fatalf("the start sent %d creates of %s, want the one whose answer was lost", conn.lost.Load(), clickHouseDurable)
	}
	requireClickHousesDurable(t, hub.js, 3)
	for _, line := range []string{"made stream " + ciLaneStreamName, "made consumer " + clickHouseDurable + " on stream " + ciLaneStreamName} {
		if got := strings.Count(output.String(), "github ci lane: "+line+" as its topology row declares it"); got != 1 {
			t.Errorf("the start logged %q %d times, want once:\n%s", line, got, output.String())
		}
	}
	if !strings.Contains(output.String(), `"create_answer_lost":true`) {
		t.Errorf("the start's line for %s names no lost create answer:\n%s", clickHouseDurable, output.String())
	}
}
