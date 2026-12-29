package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

const ciStreamInfoSubject = "$JS.API.STREAM.INFO." + ciLaneStreamName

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

func errorAnswer(code int, errCode uint16, description string) func() (*natsgo.Msg, error) {
	return func() (*natsgo.Msg, error) {
		return &natsgo.Msg{Subject: ciStreamInfoSubject, Data: fmt.Appendf(nil, `{"error":{"code":%d,"err_code":%d,"description":%q}}`, code, errCode, description)}, nil
	}
}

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
// *bus.StoreNotMadeError of the stream itself, which names its maker's repair, the topology Job
// that applies its row, followed by the hub's "not found" answer to the start's read of the
// stream; once the stream exists it starts on it. The start writes one JetStream API error line, of
// that read, and none of a create, which it did not send.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheCILaneStartMakesNoStreamWhenStreamsAreOperatorMade(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "operator-made-start", time.Hour)
	hub := startCILaneHub(t)
	sent := &creates{Requester: hub.conn}
	began := time.Now()
	err := ensureCIEventsStream(context.Background(), sent, true, 2*time.Minute, logging.New("test"))
	var notMade *bus.StoreNotMadeError
	if !errors.Is(err, bus.ErrStreamNotMade) || !errors.As(err, &notMade) || notMade.Stream != ciLaneStreamName {
		t.Fatalf("the operator-made start on a hub with no %s = %v, want a *bus.StoreNotMadeError of the stream", ciLaneStreamName, err)
	}
	const want = "ENVOY_CI_EVENTS is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again (stream not found (status 404, error code 10059))"
	if err.Error() != want {
		t.Fatalf("the operator-made start on a hub with no %s ended with\n%s\nwant\n%s", ciLaneStreamName, err, want)
	}
	if got := sent.sent.Load(); got != 0 || time.Since(began) > 30*time.Second {
		t.Fatalf("the operator-made start sent %d stream creates over %s, want none and an end at once", got, time.Since(began))
	}
	if !streamAbsent(t, hub.js, ciLaneStreamName) {
		t.Fatalf("the operator-made start made %s", ciLaneStreamName)
	}
	var answers []string
	for _, line := range lines.Entries(t) {
		if line["event"] == "envoy.jetstream_api_error" {
			answers = append(answers, fmt.Sprintf("%v %v by %v", line["family"], line["code"], line["caller"]))
		}
	}
	if want := []string{"STREAM.INFO 10059 by CreateOnly"}; !slices.Equal(answers, want) {
		t.Fatalf("the operator-made start on a hub with no %s wrote the error lines %q, want %q", ciLaneStreamName, answers, want)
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

const (
	ciStreamCreate   = "$JS.API.STREAM.CREATE." + ciLaneStreamName
	ciDurableCreate  = "$JS.API.CONSUMER.CREATE." + ciLaneStreamName + "." + clickHouseDurable
	ciDurableInfo    = "$JS.API.CONSUMER.INFO." + ciLaneStreamName + "." + clickHouseDurable
	ciMadeStream     = "github ci lane: made stream " + ciLaneStreamName + " as its topology row declares it"
	ciMadeDurable    = "github ci lane: made consumer " + clickHouseDurable + " on stream " + ciLaneStreamName + " as its topology row declares it"
	ciAckWaitDiffers = "consumer " + clickHouseDurable + " on stream " + ciLaneStreamName + ": ack_wait is"
)

type answerFunc func(subject string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error)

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

func pass(_ string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error) { return hub() }

func after(answer func(subject string) (*natsgo.Msg, error)) answerFunc {
	return func(subject string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error) {
		if _, err := hub(); err != nil {
			return nil, err
		}
		return answer(subject)
	}
}

func instead(answer func(subject string) (*natsgo.Msg, error)) answerFunc {
	return func(subject string, _ func() (*natsgo.Msg, error)) (*natsgo.Msg, error) { return answer(subject) }
}

func lostAnswer(subject string) (*natsgo.Msg, error) {
	return nil, fmt.Errorf("bus: request to %q: %w", subject, bus.ErrRequestLostWithConnection)
}

func temporarilyUnavailable(string) (*natsgo.Msg, error) {
	return errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable")()
}

func peerOffline(string) (*natsgo.Msg, error) {
	return errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement, peer offline")()
}

type madeLine struct {
	count int
	lost  bool
}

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

// If this test fails because it is brittle, delete it.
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
			name:    "a member that finds a peer offline answers, and the hub made the stream",
			script:  map[string][]answerFunc{ciStreamCreate: {after(peerOffline)}},
			creates: 1, stream: madeLine{1, true}, durable: madeLine{1, false},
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

// If this test fails because it is brittle, delete it.
func TestTheCILaneStartLogsAKeptCreateTheHubHoldsAtOtherSettingsAsADifference(t *testing.T) {
	t.Parallel()
	otherAckWait := 2 * clickHouseAckWait
	for _, row := range []struct {
		name   string
		create string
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
