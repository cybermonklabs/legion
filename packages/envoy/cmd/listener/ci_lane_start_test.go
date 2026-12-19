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

// caughtCreate passes every request to the hub but the first create whose subject is create, or
// create and a dot: that one it passes to the hub first when forward is set, then runs between, if
// any, and answers with answer(subject) in place of the hub's answer. creates counts those creates.
type caughtCreate struct {
	reconcile.Requester
	create  string
	forward bool
	between func() error
	answer  func(subject string) error
	creates atomic.Int32
}

func (c *caughtCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if subject != c.create && !strings.HasPrefix(subject, c.create+".") || c.creates.Add(1) != 1 {
		return c.Requester.RequestWithContext(ctx, subject, data)
	}
	if c.forward {
		if _, err := c.Requester.RequestWithContext(ctx, subject, data); err != nil {
			return nil, err
		}
	}
	if c.between != nil {
		if err := c.between(); err != nil {
			return nil, err
		}
	}
	return nil, c.answer(subject)
}

// madeLine is how many times the start logs that it made a store, and whether that line names a
// lost create answer.
type madeLine struct {
	count int
	lost  bool
}

// A create whose answer the drop of its connection lost (bus.ErrRequestLostWithConnection, after
// the send) is kept, and logged as made with create_answer_lost, once, when a later attempt finds
// the store as its row declares it, and before the stream's consumers: without that line the
// start, which made it, would log nothing for it. A kept create the hub did not carry out is made
// again and logged once, as made; one the hub holds at other settings is logged as that
// difference, not as made. A create that reached no responder is not kept: the store another
// writer made in the meantime gets no line.
func TestTheCILaneStartLogsAKeptCreateAsMadeOnceTheHubHoldsItAsDeclared(t *testing.T) {
	t.Parallel()
	durableCreate := "$JS.API.CONSUMER.CREATE." + ciLaneStreamName + "." + clickHouseDurable
	streamCreate := "$JS.API.STREAM.CREATE." + ciLaneStreamName
	lost := func(subject string) error {
		return fmt.Errorf("bus: request to %q: %w", subject, bus.ErrRequestLostWithConnection)
	}
	for _, row := range []struct {
		name            string
		create          string
		forward         bool
		otherAckWait    bool
		answer          func(string) error
		creates         int32
		stream, durable madeLine
		warn            string
	}{
		{"the hub made the durable", durableCreate, true, false, lost, 1, madeLine{1, false}, madeLine{1, true}, ""},
		{"the hub did not make the durable", durableCreate, false, false, lost, 2, madeLine{1, false}, madeLine{1, false}, ""},
		{"the hub holds the durable at other settings", durableCreate, true, true, lost, 1, madeLine{1, false}, madeLine{0, false},
			"consumer " + clickHouseDurable + " on stream " + ciLaneStreamName + ": ack_wait is"},
		{"the hub made the stream", streamCreate, true, false, lost, 1, madeLine{1, true}, madeLine{1, false}, ""},
		{"no responders, and another writer made the durable", durableCreate, true, false,
			func(string) error { return natsgo.ErrNoResponders }, 1, madeLine{1, false}, madeLine{0, false}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			conn := &caughtCreate{Requester: hub.conn, create: row.create, forward: row.forward, answer: row.answer}
			if row.otherAckWait {
				conn.between = func() error {
					info, err := hub.js.ConsumerInfo(ciLaneStreamName, clickHouseDurable, testnats.MaxWait(t))
					if err != nil {
						return err
					}
					config := info.Config
					config.AckWait = 2 * clickHouseAckWait
					_, err = hub.js.UpdateConsumer(ciLaneStreamName, &config, testnats.MaxWait(t))
					return err
				}
			}
			var output bytes.Buffer
			if err := ensureCIEventsStream(context.Background(), conn, 2*time.Minute, logging.NewWithWriter("test", &output)); err != nil {
				t.Fatalf("the start = %v, want the stream and the durable made or used", err)
			}
			if got := conn.creates.Load(); got != row.creates {
				t.Fatalf("the start sent %d creates of %s, want %d", got, row.create, row.creates)
			}
			if row.otherAckWait {
				info, err := hub.js.ConsumerInfo(ciLaneStreamName, clickHouseDurable, testnats.MaxWait(t))
				if err != nil || info.Config.AckWait != 2*clickHouseAckWait {
					t.Fatalf("the hub's %s after the start is %+v (%v), want its ack wait left at %s", clickHouseDurable, info, err, 2*clickHouseAckWait)
				}
			} else {
				requireClickHousesDurable(t, hub.js, 3)
			}
			lines := strings.Split(output.String(), "\n")
			at := map[string]int{}
			for _, want := range []struct {
				name string
				line madeLine
			}{
				{"stream", row.stream},
				{"durable", row.durable},
			} {
				text := "github ci lane: made stream " + ciLaneStreamName + " as its topology row declares it"
				if want.name == "durable" {
					text = "github ci lane: made consumer " + clickHouseDurable + " on stream " + ciLaneStreamName + " as its topology row declares it"
				}
				count := 0
				for i, line := range lines {
					if !strings.Contains(line, text) {
						continue
					}
					count++
					at[want.name] = i
					if lostAnswer := strings.Contains(line, `"create_answer_lost":true`); lostAnswer != want.line.lost {
						t.Errorf("the start's line for its %s names a lost create answer: %t, want %t:\n%s", want.name, lostAnswer, want.line.lost, output.String())
					}
				}
				if count != want.line.count {
					t.Fatalf("the start logged %q %d times, want %d:\n%s", text, count, want.line.count, output.String())
				}
			}
			if stream, ok := at["stream"]; ok {
				if durable, ok := at["durable"]; ok && durable < stream {
					t.Errorf("the start logged its durable's line before its stream's:\n%s", output.String())
				}
			}
			if row.warn != "" && !strings.Contains(output.String(), row.warn) {
				t.Errorf("the start logged no %q:\n%s", row.warn, output.String())
			}
		})
	}
}
