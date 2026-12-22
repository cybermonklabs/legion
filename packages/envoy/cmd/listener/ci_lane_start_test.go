package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
			if err := ensureCIEventsStream(context.Background(), reads, false, 2*time.Minute, logging.New("test")); err != nil {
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
			err := ensureCIEventsStream(context.Background(), reads, false, 2*time.Minute, logging.New("test"))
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
			err := ensureCIEventsStream(context.Background(), reads, false, 3*time.Second, logging.New("test"))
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
	if err := ensureCIEventsStream(context.Background(), reads, false, 2*time.Minute, logging.New("test")); err != nil {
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

// creates counts the stream creates that reach the hub through it.
type creates struct {
	reconcile.Requester
	sent atomic.Int32
}

func (c *creates) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.CREATE.") {
		c.sent.Add(1)
	}
	return c.Requester.RequestWithContext(ctx, subject, data)
}

// A start with ENVOY_STREAMS_OPERATOR_MADE=1 (bus.StreamsOperatorMadeEnvVar) makes no stream: on a
// hub that lacks ENVOY_CI_EVENTS it sends no create and ends at once with the
// *bus.StoreNotMadeError of the stream itself, whose repair is its maker's, the topology Job that
// applies its row, and which carries the hub's "not found" answer to the start's read of the
// stream; once the stream exists it starts on it.
func TestTheCILaneStartMakesNoStreamWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	sent := &creates{Requester: hub.conn}
	began := time.Now()
	err := ensureCIEventsStream(context.Background(), sent, true, 2*time.Minute, logging.New("test"))
	var notMade *bus.StoreNotMadeError
	if !errors.Is(err, bus.ErrStreamNotMade) || !errors.As(err, &notMade) || notMade.Stream != ciLaneStreamName || notMade.Repair() != bus.RepairTopologyJob {
		t.Fatalf("the operator-made start on a hub with no %s = %v, want a *bus.StoreNotMadeError of the stream whose repair is bus.RepairTopologyJob", ciLaneStreamName, err)
	}
	notFound := &reconcile.APIError{Code: 404, ErrCode: 10059, Description: "stream not found"}
	if want := bus.StoreNotMade(ciLaneStreamName, true, notFound).Error(); err.Error() != want {
		t.Fatalf("the operator-made start on a hub with no %s ended with\n%s\nwant\n%s", ciLaneStreamName, err, want)
	}
	if got := sent.sent.Load(); got != 0 || time.Since(began) > 30*time.Second {
		t.Fatalf("the operator-made start sent %d stream creates over %s, want none and an end at once", got, time.Since(began))
	}
	if !streamAbsent(t, hub.js, ciLaneStreamName) {
		t.Fatalf("the operator-made start made %s", ciLaneStreamName)
	}
	testnats.CreateStreamOn(t, hub.conn, ciEventsRow(t).Config())
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	if err := ensureCIEventsStream(context.Background(), sent, true, 2*time.Minute, logging.New("test")); err != nil {
		t.Fatalf("the operator-made start on the stream the hub holds = %v, want it to start", err)
	}
	if got := sent.sent.Load(); got != 0 {
		t.Fatalf("the operator-made start sent %d stream creates, want none", got)
	}
}

// The start's subjects the tests below answer in place of the hub, and the lines it logs for the
// two stores it makes.
const (
	ciStreamCreate   = "$JS.API.STREAM.CREATE." + ciLaneStreamName
	ciDurableCreate  = "$JS.API.CONSUMER.CREATE." + ciLaneStreamName + "." + clickHouseDurable
	ciDurableInfo    = "$JS.API.CONSUMER.INFO." + ciLaneStreamName + "." + clickHouseDurable
	ciMadeStream     = "github ci lane: made stream " + ciLaneStreamName + " as its topology row declares it"
	ciMadeDurable    = "github ci lane: made consumer " + clickHouseDurable + " on stream " + ciLaneStreamName + " as its topology row declares it"
	ciAckWaitDiffers = "consumer " + clickHouseDurable + " on stream " + ciLaneStreamName + ": ack_wait is"
)

// answerFunc answers one request in place of the hub; hub sends the request to the hub and
// returns the hub's answer.
type answerFunc func(subject string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error)

// scriptedHub passes every request to the hub but the n-th request on a subject of script, or below
// it (the subject and a dot), which script[subject][n] answers while it holds one. sent counts the
// requests on each subject of script, and hubAnswers holds each answer the hub gave a request an
// answerFunc sent it, with its subject.
type scriptedHub struct {
	reconcile.Requester
	script     map[string][]answerFunc
	sent       map[string]int
	hubAnswers []hubAnswer
}

type hubAnswer struct {
	subject string
	msg     *natsgo.Msg
}

func (s *scriptedHub) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	for prefix, answers := range s.script {
		if subject != prefix && !strings.HasPrefix(subject, prefix+".") {
			continue
		}
		n := s.sent[prefix]
		s.sent[prefix]++
		if n < len(answers) {
			return answers[n](subject, func() (*natsgo.Msg, error) {
				msg, err := s.Requester.RequestWithContext(ctx, subject, data)
				if err == nil {
					s.hubAnswers = append(s.hubAnswers, hubAnswer{subject, msg})
				}
				return msg, err
			})
		}
	}
	return s.Requester.RequestWithContext(ctx, subject, data)
}

// requireCreatesAccepted fails t for each create the hub answered with an error: a row whose
// create reached the hub first means the hub to have carried it out.
func (s *scriptedHub) requireCreatesAccepted(t *testing.T) {
	t.Helper()
	for _, answer := range s.hubAnswers {
		if !strings.Contains(answer.subject, ".CREATE.") {
			continue
		}
		var decoded struct{ Error any }
		if err := json.Unmarshal(answer.msg.Data, &decoded); err != nil || decoded.Error != nil {
			t.Errorf("the hub answered the create on %s with %s (%v), want it carried out", answer.subject, answer.msg.Data, err)
		}
	}
}

// pass sends the request to the hub and returns the hub's answer.
func pass(_ string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error) { return hub() }

// after sends the request to the hub, then answers it with answer in place of the hub's answer.
func after(answer func(subject string) (*natsgo.Msg, error)) answerFunc {
	return func(subject string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error) {
		if _, err := hub(); err != nil {
			return nil, err
		}
		return answer(subject)
	}
}

// instead answers the request with answer and sends nothing to the hub.
func instead(answer func(subject string) (*natsgo.Msg, error)) answerFunc {
	return func(subject string, _ func() (*natsgo.Msg, error)) (*natsgo.Msg, error) { return answer(subject) }
}

// lostAnswer is the loss of a request's connection after its send (bus.ErrRequestLostWithConnection,
// not unsent), as a drop that cut the reply off gives it.
func lostAnswer(subject string) (*natsgo.Msg, error) {
	return nil, fmt.Errorf("bus: request to %q: %w", subject, bus.ErrRequestLostWithConnection)
}

// temporarilyUnavailable is the answer each member that sees no meta leader gives a create.
func temporarilyUnavailable(string) (*natsgo.Msg, error) {
	return errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable")()
}

// madeLine is how many times the start logs that it made a store, and whether those lines name a
// lost create answer.
type madeLine struct {
	count int
	lost  bool
}

// requireMadeLines fails t unless output logs that the start made the stream and the durable as
// stream and durable say, with the stream's line before the durable's where it logs both.
func requireMadeLines(t *testing.T, output string, stream, durable madeLine) {
	t.Helper()
	for _, store := range []struct {
		msg  string
		want madeLine
	}{{ciMadeStream, stream}, {ciMadeDurable, durable}} {
		wantLost := 0
		if store.want.lost {
			wantLost = store.want.count
		}
		lines, lost := linesIn(output, store.msg, nil), linesIn(output, store.msg, map[string]any{"create_answer_lost": true})
		if len(lines) != store.want.count || len(lost) != wantLost {
			t.Errorf("the start logged %q %d times, %d of them with create_answer_lost; want %d, %d:\n%s", store.msg, len(lines), len(lost), store.want.count, wantLost, output)
		}
	}
	if s, d := strings.Index(output, `"msg":"`+ciMadeStream+`"`), strings.Index(output, `"msg":"`+ciMadeDurable+`"`); s >= 0 && d >= 0 && d < s {
		t.Errorf("the start logged its durable's line before its stream's:\n%s", output)
	}
}

// A create that may have reached the meta leader with no answer from it is kept, and logged as
// made with create_answer_lost, once, when an attempt that ends with no error finds the store as
// its row declares it, and before the stream's consumers: the loss of the reply with its
// connection, and the "temporarily unavailable" a member that sees no meta leader answers while
// the leader makes the store. Without that line the start, which made it, would log nothing for
// it. A kept create the hub did not carry out is made again and logged once, as made; one lost
// twice is logged once; an attempt that ends with an error logs no kept create. A create that
// reached no responder is not kept: the store another writer made in the meantime gets no line.
func TestTheCILaneStartLogsAKeptCreateAsMadeOnceTheHubHoldsItAsDeclared(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		script          map[string][]answerFunc
		creates         int
		stream, durable madeLine
	}{
		{
			name:    "the hub made the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {after(lostAnswer)}},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name:    "the hub did not make the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {instead(lostAnswer)}},
			creates: 2, stream: madeLine{1, false}, durable: madeLine{1, false},
		},
		{
			name:    "the hub made the stream",
			script:  map[string][]answerFunc{ciStreamCreate: {after(lostAnswer)}},
			creates: 1, stream: madeLine{1, true}, durable: madeLine{1, false},
		},
		{
			name:    "a member that sees no meta leader answers, and the leader made the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {after(temporarilyUnavailable)}},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name:    "two creates of the durable lose their answers, and the hub made the second",
			script:  map[string][]answerFunc{ciDurableCreate: {instead(lostAnswer), after(lostAnswer)}},
			creates: 2, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name: "the hub made the durable, and the next read of it fails once",
			script: map[string][]answerFunc{
				ciDurableCreate: {after(lostAnswer)},
				ciDurableInfo:   {pass, instead(temporarilyUnavailable)},
			},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name:    "no responders, and another writer made the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {after(func(string) (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders })}},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{0, false},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			conn := &scriptedHub{Requester: hub.conn, script: row.script, sent: map[string]int{}}
			var output bytes.Buffer
			if err := ensureCIEventsStream(context.Background(), conn, false, 2*time.Minute, logging.NewWithWriter("test", &output)); err != nil {
				t.Fatalf("the start = %v, want the stream and the durable made or used", err)
			}
			conn.requireCreatesAccepted(t)
			create := ciDurableCreate
			if _, ok := row.script[ciStreamCreate]; ok {
				create = ciStreamCreate
			}
			if got := conn.sent[create]; got != row.creates {
				t.Fatalf("the start sent %d creates on %s, want %d", got, create, row.creates)
			}
			requireClickHousesDurable(t, hub.js, 3)
			requireMadeLines(t, output.String(), row.stream, row.durable)
		})
	}
}

// A kept create whose store the next attempt finds held at other settings is logged as that
// difference, not as made; a kept stream is still logged as made when the hub holds its durable,
// which the start did not create, at other settings.
func TestTheCILaneStartLogsAKeptCreateTheHubHoldsAtOtherSettingsAsADifference(t *testing.T) {
	t.Parallel()
	otherAckWait := 2 * clickHouseAckWait
	for _, row := range []struct {
		name   string
		create string
		// change runs on the hub after the caught create reached it, before its answer is lost.
		change func(hub *ciLaneHub) error
		stream madeLine
	}{
		{
			name:   "the durable's create, and the hub changes its ack wait",
			create: ciDurableCreate,
			change: func(hub *ciLaneHub) error {
				info, err := hub.js.ConsumerInfo(ciLaneStreamName, clickHouseDurable, testnats.MaxWait(t))
				if err != nil {
					return err
				}
				config := info.Config
				config.AckWait = otherAckWait
				_, err = hub.js.UpdateConsumer(ciLaneStreamName, &config, testnats.MaxWait(t))
				return err
			},
			stream: madeLine{1, false},
		},
		{
			name:   "the stream's create, and another writer makes the durable at another ack wait",
			create: ciStreamCreate,
			change: func(hub *ciLaneHub) error {
				for _, consumer := range ciEventsRow(t).Consumers {
					if consumer.Config.Durable == clickHouseDurable {
						config := consumer.Config
						config.AckWait = otherAckWait
						_, err := hub.js.AddConsumer(ciLaneStreamName, &config, testnats.MaxWait(t))
						return err
					}
				}
				return fmt.Errorf("the topology row declares no %s", clickHouseDurable)
			},
			stream: madeLine{1, true},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			changeThenLose := after(func(subject string) (*natsgo.Msg, error) {
				if err := row.change(hub); err != nil {
					return nil, err
				}
				return lostAnswer(subject)
			})
			conn := &scriptedHub{Requester: hub.conn, script: map[string][]answerFunc{row.create: {changeThenLose}}, sent: map[string]int{}}
			var output bytes.Buffer
			if err := ensureCIEventsStream(context.Background(), conn, false, 2*time.Minute, logging.NewWithWriter("test", &output)); err != nil {
				t.Fatalf("the start = %v, want the stream and the durable made or used", err)
			}
			conn.requireCreatesAccepted(t)
			info, err := hub.js.ConsumerInfo(ciLaneStreamName, clickHouseDurable, testnats.MaxWait(t))
			if err != nil || info.Config.AckWait != otherAckWait {
				t.Fatalf("the hub's %s after the start is %+v (%v), want its ack wait left at %s", clickHouseDurable, info, err, otherAckWait)
			}
			requireMadeLines(t, output.String(), row.stream, madeLine{0, false})
			if !strings.Contains(output.String(), ciAckWaitDiffers) {
				t.Errorf("the start logged no %q:\n%s", ciAckWaitDiffers, output.String())
			}
		})
	}
}
