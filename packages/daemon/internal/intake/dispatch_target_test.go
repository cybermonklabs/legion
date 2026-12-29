package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const anotherRepositorysSubject = "notifications.github.elsewhere.other.pr.1"

func TestABusyDispatchConsumerReachedItsTargetOnceItsOwnEventsOfThenAreHandled(t *testing.T) {
	t.Parallel()
	const later = 3
	for _, tc := range []struct {
		name    string
		foreign []uint64
		waiting []uint64
		restart bool
		dropped uint64
		target  int64
		want    bool
	}{
		{name: "a later event fails, and somebody else's message was last", foreign: []uint64{2}, waiting: []uint64{later}, target: 1, want: true},
		{name: "a later event fails, and an event of its own was last", foreign: []uint64{1}, waiting: []uint64{later}, target: 2, want: true},
		{name: "a later event fails, and none of its own was stored", foreign: []uint64{1, 2}, waiting: []uint64{later}, target: 0, want: true},
		{name: "the last event of its own fails, and somebody else's message was last", foreign: []uint64{2}, waiting: []uint64{1}, target: 1},
		{name: "the last event of its own fails", foreign: []uint64{1}, waiting: []uint64{2}, target: 2},
		{name: "an event before the last of its own fails", waiting: []uint64{1}, target: 2},
		{name: "an earlier process left an event open, and a later one fails", foreign: []uint64{2}, waiting: []uint64{1, later}, restart: true, target: 1},
		{name: "an earlier process left an event open, and the server drops a later one in hand", foreign: []uint64{2}, waiting: []uint64{1, later}, restart: true, dropped: later, target: 1},
		{name: "the server drops the open event before the target, and a later one fails", waiting: []uint64{1, later}, dropped: 1, target: 2, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js, stream := testJetStream(t)
			pool, feed := migratedPool(t), newDispatchFeed()
			spec := specRedeliveringOnlyWhatIsNaked()
			spec.ReadDispatchEvent = feed.read
			durable := dispatchConsumerName(spec.Project)
			key := func(seq uint64) string { return fmt.Sprintf("CAPTURE-%d", seq) }
			var calls atomic.Int32
			handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				defer calls.Add(1)
				issue, _ := fact.namedIssue()
				if slices.ContainsFunc(tc.waiting, func(seq uint64) bool { return key(seq) == issue }) {
					return Result{}, &RetryLater{After: time.Hour, Waiting: true, Err: errors.New("this event waits an hour")}
				}
				return Result{}, nil
			})
			consumers := openLagConsumers(t, js, pool, spec)
			stop := runConsumers(t, consumers, handler)
			defer func() { stop() }()
			handled, open := 0, 0
			settled := func(last uint64) {
				t.Helper()
				testwait.Eventually(t, fmt.Sprintf("each event through %d handled or waiting", last), func() bool {
					info := consumerInfo(t, stream, durable)
					return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == open && int(calls.Load()) == handled
				})
			}
			send := func(seq uint64) {
				t.Helper()
				if slices.Contains(tc.foreign, seq) {
					publish(t, js, anotherRepositorysSubject, []byte(`{}`))
					return
				}
				publishIssueEvent(t, js, feed, key(seq), int(seq))
				handled++
				if slices.Contains(tc.waiting, seq) {
					open++
				}
				settled(seq)
			}
			for seq := uint64(1); seq < later; seq++ {
				send(seq)
			}
			target, err := consumers.DispatchTarget(ctx)
			if err != nil {
				t.Fatalf("DispatchTarget: %v", err)
			}
			if target != tc.target {
				t.Errorf("DispatchTarget = %d, want %d, the last event of the consumer's own", target, tc.target)
			}
			if tc.restart {
				stop()
				consumers = openLagConsumers(t, js, pool, spec)
				stop = runConsumers(t, consumers, handler)
			}
			send(later)
			if tc.dropped != 0 {
				if err := stream.DeleteMsg(ctx, tc.dropped); err != nil {
					t.Fatalf("drop message %d: %v", tc.dropped, err)
				}
				open--
				settled(later)
			}
			for name, read := range map[string]func(context.Context) (DispatchConsumerPosition, error){
				"DispatchPosition": consumers.DispatchPosition, "ReconcilePosition": consumers.ReconcilePosition,
			} {
				position, err := read(ctx)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := position.Reached(target); got != tc.want || position.Idle {
					t.Errorf("%s = %+v: reached the target %d = %t, want %t from a busy consumer", name, position, target, got, tc.want)
				}
			}
		})
	}
}

func TestTheDispatchTargetFollowsTheFiltersOfTheRunningConsumer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	consumers := openLagConsumers(t, js, migratedPool(t), specRedeliveringOnlyWhatIsNaked())
	target := func() int64 {
		t.Helper()
		got, err := consumers.DispatchTarget(ctx)
		if err != nil {
			t.Fatalf("DispatchTarget: %v", err)
		}
		return got
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	if got := target(); got != 1 {
		t.Fatalf("DispatchTarget = %d before the consumer reads ACME, want 1", got)
	}
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	if got := target(); got != 2 {
		t.Fatalf("DispatchTarget = %d once the consumer reads ACME, want 2", got)
	}
}

const (
	targetFallback  = "so a reconcile waits for the stream's last message"
	readBoundPassed = "the read's bound passed"
)

func TestADispatchTargetThatIsNotReadIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 1 || strings.Contains(logs.String(), targetFallback) {
		t.Fatalf("control: DispatchTarget = %d, %v beside filters that are empty, want 1 and no warning:\n%s", target, err, logs)
	}
	consumers.stream = filterAnswers{Stream: consumers.stream, answers: map[string]func(context.Context) error{
		projectEventSubject(spec.Project, projectRankEventTypes[1]): func(context.Context) error { return context.DeadlineExceeded },
	}}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 2 {
		t.Errorf("DispatchTarget = %d, %v with one filter's read unanswered, want the stream's last message, 2", target, err)
	}
	if !strings.Contains(logs.String(), targetFallback) || !strings.Contains(logs.String(), readBoundPassed) {
		t.Errorf("the log does not say what the reconcile waits for, and that the read got no answer:\n%s", logs)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if target, err := consumers.DispatchTarget(stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("DispatchTarget = %d, %v at the daemon's stop, want it canceled", target, err)
	}
}

func TestADispatchTargetWithAMessageThatNATSCannotReadIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server, url := testnats.StartInProcess(t)
	conn, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, Storage: jetstream.FileStorage}); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	rank, issue, foreign := []byte(`{"of":"the ranks"}`), []byte(`{"of":"an issue"}`), []byte(`{"of":"somebody else"}`)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", issue)
	publish(t, js, projectEventSubject(spec.Project, projectRankEventTypes[0]), rank)
	publish(t, js, anotherRepositorysSubject, foreign)
	for _, state := range []struct {
		name     string
		flipped  [][]byte
		target   int64
		fallback int
	}{
		{name: "every message can be read", target: 2},
		{name: "the issue's event cannot be read, and a later one of its own can", flipped: [][]byte{issue}, target: 3, fallback: 1},
		{name: "no message can be read", flipped: [][]byte{rank, foreign}, target: 3, fallback: 2},
		{name: "every message can be read again", flipped: [][]byte{issue, rank, foreign}, target: 2, fallback: 2},
	} {
		if len(state.flipped) > 0 {
			before := conn.Stats().Reconnects
			server.FlipStored(t, notificationStream, state.flipped...)
			testwait.Until(t, "the client to reconnect after the server's restart", func() (uint64, bool) {
				reconnects := conn.Stats().Reconnects
				return reconnects, reconnects > before && conn.IsConnected()
			})
		}
		if target, err := consumers.DispatchTarget(ctx); err != nil || target != state.target {
			t.Errorf("%s: DispatchTarget = %d, %v, want %d", state.name, target, err, state.target)
		}
		if warned := strings.Count(logs.String(), targetFallback); warned != state.fallback {
			t.Errorf("%s: the log says %d times that the reconcile waits for the stream's last message, want %d:\n%s", state.name, warned, state.fallback, logs)
		}
	}
	if strings.Contains(logs.String(), readBoundPassed) {
		t.Errorf("the log says that a read got no answer, although NATS answered each:\n%s", logs)
	}
}

func TestADispatchTargetWithoutACountIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	rank := projectEventSubject(spec.Project, projectRankEventTypes[0])
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, rank, []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	consumers.stream = filterAnswers{Stream: consumers.stream, countErr: context.DeadlineExceeded, answers: map[string]func(context.Context) error{
		rank: func(context.Context) error { return jetstream.ErrMsgNotFound },
	}}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 3 {
		t.Errorf("DispatchTarget = %d, %v while the count of a filter that reads as empty gets no answer, want the stream's last message, 3", target, err)
	}
	if !strings.Contains(logs.String(), targetFallback) || strings.Contains(logs.String(), readBoundPassed) {
		t.Errorf("the log does not say what the reconcile waits for, or names the right to read a message although each read of one was answered:\n%s", logs)
	}
}

type unansweredInfo struct{ consumerNaming }

func (unansweredInfo) info(ctx context.Context, _ string) (*jetstream.ConsumerInfo, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestADispatchTargetWithoutTheConsumersInfoIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx, clock := testwait.Context(t), clocktest.New(time.Now())
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clock
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	consumers.names = unansweredInfo{consumers.names}
	type answer struct {
		target int64
		err    error
	}
	got := answerOnceArmed(t, clock, "DispatchTarget", fmt.Sprintf("the read of the consumer's info armed at the bound of %s", dispatchTargetBound),
		[]time.Time{clock.Now().Add(dispatchTargetBound)}, func() answer {
			target, err := consumers.DispatchTarget(ctx)
			return answer{target, err}
		})
	if got.err != nil || got.target != 2 {
		t.Errorf("DispatchTarget = %d, %v while the consumer's info gets no answer, want the stream's last message, 2", got.target, got.err)
	}
	if !strings.Contains(logs.String(), targetFallback) || strings.Contains(logs.String(), readBoundPassed) {
		t.Errorf("the log does not say what the reconcile waits for, or names the right to read a message although none was read:\n%s", logs)
	}
}

func TestADispatchTargetBeforeAWaitingEventIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	awaitWaiting(t, stream, dispatchConsumerName(spec.Project), 1)
	consumers.stream = filterAnswers{Stream: consumers.stream, uncounted: true, answers: map[string]func(context.Context) error{
		"notifications.dispatch.issue.>": func(context.Context) error { return jetstream.ErrMsgNotFound },
	}}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 2 {
		t.Errorf("DispatchTarget = %d, %v while the stream neither finds nor counts an event that the consumer has yet to deliver, want the stream's last message, 2", target, err)
	}
}

func TestADispatchTargetBeforeAnOpenEventIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := specRedeliveringOnlyWhatIsNaked()
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	durable, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	handled, err := durable.Next()
	if err != nil {
		t.Fatal(err)
	}
	if err := handled.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := durable.Next(); err != nil {
		t.Fatalf("take ACME's event and leave it open: %v", err)
	}
	if err := consumers.SetRankProjects(ctx, nil); err != nil {
		t.Fatal(err)
	}
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if info := consumerInfo(t, stream, dispatchConsumerName(spec.Project)); info.AckFloor.Stream != 1 || info.NumAckPending != 1 {
		t.Fatalf("UNKNOWN: the consumer has the ack floor %d and %d open, want 1 and the one of ACME", info.AckFloor.Stream, info.NumAckPending)
	}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 3 {
		t.Errorf("DispatchTarget = %d, %v with an event open after the last one on the consumer's subjects, want the stream's last message, 3", target, err)
	}
}

func TestTheReadsOfADispatchTargetHaveOneBound(t *testing.T) {
	t.Parallel()
	ctx, clock := testwait.Context(t), clocktest.New(time.Now())
	js, _ := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	filters := consumerFilters(consumerInfo(t, consumers.stream, dispatchConsumerName(spec.Project)).Config)
	asked := make(chan struct{}, len(filters))
	unanswered := func(reading context.Context) error {
		asked <- struct{}{}
		<-reading.Done()
		return reading.Err()
	}
	answers := map[string]func(context.Context) error{}
	for _, filter := range filters {
		answers[filter] = unanswered
	}
	consumers.stream = filterAnswers{Stream: consumers.stream, answers: answers}
	type answer struct {
		target int64
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		target, err := consumers.DispatchTarget(ctx)
		answered <- answer{target, err}
	}()
	testwait.Receive(t, "a read of the last message on one of the consumer's subjects", asked)
	bound := clock.Now().Add(dispatchTargetBound)
	if armed := clock.Armed(); !slices.Equal(armed, []time.Time{bound}) {
		t.Fatalf("the reads are armed at %v, want their one bound of %s, %v", armed, dispatchTargetBound, bound)
	}
	clock.Set(bound)
	got := testwait.Receive(t, "DispatchTarget's answer once the clock reached the bound of its reads", answered)
	if got.err != nil || got.target != 2 {
		t.Errorf("DispatchTarget = %d, %v, want the stream's last message, 2", got.target, got.err)
	}
}

type filterAnswers struct {
	jetstream.Stream
	answers   map[string]func(context.Context) error
	uncounted bool
	countErr  error
}

func (s filterAnswers) Info(ctx context.Context, opts ...jetstream.StreamInfoOpt) (*jetstream.StreamInfo, error) {
	if s.countErr != nil {
		return nil, s.countErr
	}
	info, err := s.Stream.Info(ctx, opts...)
	if err == nil && s.uncounted {
		info.State.Subjects = nil
	}
	return info, err
}

func (s filterAnswers) GetLastMsgForSubject(ctx context.Context, subject string) (*jetstream.RawStreamMsg, error) {
	if answer := s.answers[subject]; answer != nil {
		if err := answer(ctx); err != nil {
			return nil, err
		}
	}
	return s.Stream.GetLastMsgForSubject(ctx, subject)
}
