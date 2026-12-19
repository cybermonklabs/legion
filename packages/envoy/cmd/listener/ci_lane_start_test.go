package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// ciStreamInfoSubject is the read the listener's start makes of ENVOY_CI_EVENTS.
const ciStreamInfoSubject = "$JS.API.STREAM.INFO." + ciLaneStreamName

// ciStreamCreateSubject is the create the listener's start makes of ENVOY_CI_EVENTS.
const ciStreamCreateSubject = "$JS.API.STREAM.CREATE." + ciLaneStreamName

// failingReads answers the first `failures` reads of ENVOY_CI_EVENTS with answer, until lifted is
// set, and passes every other request, and every later read, to the hub; reads counts every read of
// the stream. With dropCreates set, it sends that many of the stream's creates to the hub and then
// holds each one's reply back until the request's context ends, as a reply the hub dropped is.
type failingReads struct {
	reconcile.Requester
	failures    int32
	answer      func() (*natsgo.Msg, error)
	reads       atomic.Int32
	lifted      atomic.Bool
	dropCreates int32
	creates     atomic.Int32
}

func (f *failingReads) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	// The listener's requester (bus.APIRequester) bounds each request that carries no deadline of
	// its own (bus.Client.request), so a reply the hub drops is a try that drew no answer, which the
	// start rule tries again; the hub's raw connection bounds nothing, and such a reply would hold the
	// step, and the row, until the package's timeout. The rows call the step as main does, with no
	// deadline, so the stand-in bounds each request as the listener's requester does.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bus.RequestTimeout)
		defer cancel()
	}
	if subject == ciStreamInfoSubject && f.reads.Add(1) <= f.failures && !f.lifted.Load() {
		return f.answer()
	}
	if subject == ciStreamCreateSubject && f.creates.Add(1) <= f.dropCreates {
		if _, err := f.Requester.RequestWithContext(ctx, subject, data); err != nil {
			return nil, err
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.Requester.RequestWithContext(ctx, subject, data)
}

// errorAnswer is a JetStream API answer holding the error of status code and error code errCode.
func errorAnswer(code int, errCode uint16, description string) func() (*natsgo.Msg, error) {
	return func() (*natsgo.Msg, error) {
		return &natsgo.Msg{Subject: ciStreamInfoSubject, Data: fmt.Appendf(nil, `{"error":{"code":%d,"err_code":%d,"description":%q}}`, code, errCode, description)}, nil
	}
}

// grantDenial is a read of ENVOY_CI_EVENTS the NATS grant refuses, as the listener client's
// requester returns it (bus.APIRequester): ErrPublishDenied naming the subject, with the server's
// violation.
func grantDenial() (*natsgo.Msg, error) {
	violation := fmt.Errorf("%w: Permissions Violation for Publish to %q", natsgo.ErrPermissionViolation, ciStreamInfoSubject)
	return nil, fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, ciStreamInfoSubject, violation)
}

// startCILane runs the CI lane's start step against reads as main runs it (openCIEventsStream),
// logging to logs, and returns a channel closed once the step has returned.
func startCILane(t *testing.T, reads *failingReads, logs *logtest.Buffer) <-chan struct{} {
	t.Helper()
	row := ciEventsRow(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		openCIEventsStream(context.Background(), reads, row, logging.NewWithWriter("test", logs))
	}()
	return done
}

// ciLaneLines is each line of logs named line whose attributes hold the stream and each value of
// where.
func ciLaneLines(logs *logtest.Buffer, line string, where map[string]any) []map[string]any {
	held := map[string]any{"stream": ciLaneStreamName}
	for key, value := range where {
		held[key] = value
	}
	return linesIn(logs.String(), line, held)
}

// A first read of ENVOY_CI_EVENTS that draws no answer within its bound, as during an election of
// the stream's leader, or the answer "temporarily unavailable", or "no suitable peers", as while
// one of the hub's servers restarts, does not end the listener's start: the start rule logs each
// try, the first two at WARN every startRetry and the cluster's answers on its own line with the
// copies the row declares, reads again, and creates the stream once the hub answers.
func TestTheCILaneStartReadsAgainAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
		line   string
		where  map[string]any
	}{
		{"no answer within the read's bound", func() (*natsgo.Msg, error) { return nil, context.DeadlineExceeded },
			ciEventsStreamFailedLine, map[string]any{"level": "WARN", "retry_in": startRetry.String()}},
		{"no responders", func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders },
			ciEventsStreamFailedLine, map[string]any{"level": "WARN", "retry_in": startRetry.String()}},
		{"temporarily unavailable", errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable"),
			clusterStateLine, map[string]any{"level": "WARN", "declared_replicas": float64(3), "code": float64(reconcile.ErrCodeTemporarilyUnavailable)}},
		{"no suitable peers", errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement"),
			clusterStateLine, map[string]any{"level": "ERROR", "declared_replicas": float64(3), "code": float64(reconcile.ErrCodeNoSuitablePeers)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			reads := &failingReads{Requester: hub.conn, failures: 2, answer: row.answer}
			var logs logtest.Buffer
			testwait.Receive(t, "the CI lane's start step to make the stream after two failed reads", startCILane(t, reads, &logs))
			if got := reads.reads.Load(); got <= reads.failures {
				t.Fatalf("the start read the stream %d times, want a read after the %d that failed", got, reads.failures)
			}
			if streamAbsent(t, hub.js, ciLaneStreamName) {
				t.Fatalf("the start made no %s", ciLaneStreamName)
			}
			if lines := ciLaneLines(&logs, row.line, row.where); len(lines) != int(reads.failures) {
				t.Fatalf("the start logged %d lines %q with %v, want one at each of the %d failed tries:\n%s", len(lines), row.line, row.where, reads.failures, logs.String())
			}
		})
	}
}

// A read of ENVOY_CI_EVENTS that the hub refuses does not end the start either: every pod of the
// machine connects as one NATS user and would be refused alike, so an exit would only send each
// into a crash loop. A call the grant denies, an answer from the cluster's state other than the
// two above (insufficient resources), and an answer to the read itself are each logged at each
// try on their own line, the wait doubling from 1 s, and the start reads again until the hub lets
// the read through.
func TestTheCILaneStartNamesARefusedReadAndReadsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
		line   string
		where  map[string]any
	}{
		{"denied by the grant", grantDenial,
			ciEventsStreamRefusedLine, map[string]any{"level": "ERROR", "grant": webhookListenerGrant, "subject": ciStreamInfoSubject}},
		{"an error answer", errorAnswer(503, 10023, "insufficient resources"),
			clusterStateLine, map[string]any{"level": "WARN", "declared_replicas": float64(3), "code": float64(10023)}},
		{"an answer to the read itself", errorAnswer(400, 10039, "jetstream not enabled for account"),
			ciEventsStreamFailedLine, map[string]any{"level": "ERROR"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			reads := &failingReads{Requester: hub.conn, failures: 2, answer: row.answer}
			var logs logtest.Buffer
			testwait.Receive(t, "the CI lane's start step to make the stream after two refused reads", startCILane(t, reads, &logs))
			if got := reads.reads.Load(); got <= reads.failures {
				t.Fatalf("the start read the stream %d times, want a read after the %d refused", got, reads.failures)
			}
			if streamAbsent(t, hub.js, ciLaneStreamName) {
				t.Fatalf("the start made no %s", ciLaneStreamName)
			}
			lines := ciLaneLines(&logs, row.line, row.where)
			if len(lines) != int(reads.failures) {
				t.Fatalf("the start logged %d lines %q with %v, want one at each of the %d refused tries:\n%s", len(lines), row.line, row.where, reads.failures, logs.String())
			}
			for index, wait := range []string{"1s", "2s"} {
				if lines[index]["retry_in"] != wait {
					t.Fatalf("refusal %d = %v, want retry_in %s", index+1, lines[index], wait)
				}
			}
		})
	}
}

// A stream that answers no read for as long as its election lasts, or a hub with too few servers
// up to place it, is waited out: the start goes on trying, logging each try, for as long as the
// hub answers so, and makes the stream at the first try after.
func TestTheCILaneStartWaitsOutAStreamWithNoLeader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
		line   string
		level  string
	}{
		{"no responders", func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders }, ciEventsStreamFailedLine, "WARN"},
		{"no suitable peers", errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement"), clusterStateLine, "ERROR"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			reads := &failingReads{Requester: hub.conn, failures: 1 << 30, answer: row.answer}
			var logs logtest.Buffer
			done := startCILane(t, reads, &logs)
			testwait.Until(t, fmt.Sprintf("the start to log %q at three tries while the hub answers %s", row.line, row.name), func() (int, bool) {
				select {
				case <-done:
					t.Fatalf("the start returned while the hub answered %s to every read:\n%s", row.name, logs.String())
				default:
				}
				tries := len(ciLaneLines(&logs, row.line, map[string]any{"level": row.level}))
				return tries, tries >= 3
			})
			reads.lifted.Store(true)
			testwait.Receive(t, "the CI lane's start step to make the stream once the hub answers", done)
			if streamAbsent(t, hub.js, ciLaneStreamName) {
				t.Fatalf("the start made no %s", ciLaneStreamName)
			}
		})
	}
}

// A lagging member answers "not found" for a stream the hub holds, both before the create the hub
// refuses as existing and after it. The start logs that try at ERROR and reads again.
func TestTheCILaneStartReadsAgainWhenTheReadAfterACreateStillFindsNothing(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	differing := ciEventsRow(t).Config()
	differing.MaxBytes = 1 << 30
	testnats.CreateStreamOn(t, hub.conn, differing)
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	reads := &failingReads{Requester: hub.conn, failures: 2, answer: errorAnswer(404, 10059, "stream not found")}
	var logs logtest.Buffer
	testwait.Receive(t, "the CI lane's start step to read the held stream again", startCILane(t, reads, &logs))
	if got := reads.reads.Load(); got <= reads.failures {
		t.Fatalf("the start read the stream %d times, want a read after the %d that found nothing", got, reads.failures)
	}
	if lines := ciLaneLines(&logs, ciEventsStreamFailedLine, map[string]any{"level": "ERROR"}); len(lines) != 1 {
		t.Fatalf("the start logged %d lines %q at ERROR, want one, for the try whose second read still found nothing:\n%s", len(lines), ciEventsStreamFailedLine, logs.String())
	}
	info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != 1<<30 {
		t.Fatalf("the stream after the start is %+v (%v), want the held byte limit %d", info, err, 1<<30)
	}
}

// The hub makes the stream but its answer to the create never comes, as a reply lost under load is.
// The create is a try that drew no answer within the request's bound: the start logs it at WARN,
// reads again, finds the stream it made, and goes on, rather than waiting on the lost reply.
func TestTheCILaneStartReadsAgainAfterACreateWhoseAnswerNeverCame(t *testing.T) {
	t.Parallel()
	hub := startCILaneHub(t)
	reads := &failingReads{Requester: hub.conn, dropCreates: 1}
	var logs logtest.Buffer
	testwait.Receive(t, "the CI lane's start step to go on after a create whose answer never came", startCILane(t, reads, &logs))
	if got := reads.creates.Load(); got != 1 {
		t.Fatalf("the start sent %d creates of the stream, want the one whose answer never came, then a read that found it", got)
	}
	if lines := ciLaneLines(&logs, ciEventsStreamFailedLine, map[string]any{"level": "WARN", "retry_in": startRetry.String()}); len(lines) != 1 {
		t.Fatalf("the start logged %d lines %q at WARN, want one, for the create whose answer never came:\n%s", len(lines), ciEventsStreamFailedLine, logs.String())
	}
	if streamAbsent(t, hub.js, ciLaneStreamName) {
		t.Fatalf("the hub holds no %s after the start", ciLaneStreamName)
	}
}
