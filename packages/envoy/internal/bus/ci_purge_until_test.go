package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIPurgeRequestsKeepTheConstructedWallGiveUp(t *testing.T) {
	t.Parallel()
	for _, earlierCaller := range []bool{false, true} {
		name := "operator end"
		if earlierCaller {
			name = "earlier caller end"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				wire := newUntilWire(t)
				conn := wire.Connect(t)
				js, err := conn.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				refused, refuse := context.WithCancelCause(context.Background())
				operator := &CIPurgeOperator{conn: conn, js: js, refused: refused, release: refuse}
				t.Cleanup(operator.Close)
				giveUp := time.Now().Add(5 * time.Second)
				WithCIPurgeWaitUntil(clock.DeadlineAt(giveUp, true))(operator)
				caller := testwait.Context(t)
				selectedEnd := giveUp
				if end, ok := caller.Deadline(); ok && end.Before(selectedEnd) {
					selectedEnd = end
				}
				if earlierCaller {
					selectedEnd = time.Now().Add(time.Second)
					var cancel context.CancelFunc
					caller, cancel = context.WithDeadline(caller, selectedEnd)
					defer cancel()
				}
				subject := "$JS.API.STREAM.INFO." + cievidence.CopiesStream
				held := wire.Hold(subject)
				type completion struct {
					err error
					at  time.Time
				}
				answered := make(chan completion, 1)
				go func() {
					_, err := operator.InspectCIPurge(caller, 0)
					answered <- completion{err: err, at: time.Now()}
				}()
				testwait.Receive(t, "the operator's real stream-info reply to be withheld", held.Withheld())
				got := testwait.Receive(t, "the withheld operator request to end at its selected caller or wall end", answered)
				if !errors.Is(got.err, context.DeadlineExceeded) || !got.at.Equal(selectedEnd) {
					t.Fatalf("inspect answered %v at %s, want deadline at selected end %s", got.err, got.at, selectedEnd)
				}
				ended, cancel := context.WithDeadline(testwait.Context(t), giveUp)
				defer cancel()
				testwait.Receive(t, "the original operator end before invoking it again", ended.Done())
				before := wire.Sent(subject)
				if _, err := operator.InspectCIPurge(testwait.Context(t), 0); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("inspect after the same give-up answered %v, want context.DeadlineExceeded", err)
				}
				if sent := wire.Sent(subject); sent != before {
					t.Fatalf("inspect after give-up sent %d new native requests, want none", sent-before)
				}
			})
		})
	}
}

func TestCIPurgeUnboundedRequestKeepsEarlierCancellation(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	operator, err := ConnectCIPurgeOperator([]string{hold.URL()}, "unused", "purge-unbounded", WithCIPurgeWaitUntil(clock.DeadlineAt(time.Time{}, false)))
	if err != nil {
		t.Fatalf("connect the operator: %v", err)
	}
	t.Cleanup(operator.Close)
	t.Cleanup(hold.Release)
	held := hold.Hold("$JS.API.STREAM.INFO." + cievidence.CopiesStream)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := operator.InspectCIPurge(ctx, 0)
		answered <- err
	}()
	testwait.Receive(t, "the unbounded operator's reply to be withheld", held.Withheld())
	cancel()
	if err := testwait.Receive(t, "the unbounded operator request to preserve caller cancellation", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("inspect after caller cancellation answered %v, want context.Canceled", err)
	}
}

func TestCIPurgeUnboundedNativeManagementKeepsCallerCancellation(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js := jetStreamUntilTheGiveUp(t, conn)
	if _, err := js.AddStream(&nats.StreamConfig{Name: cievidence.CopiesStream, Subjects: []string{cievidence.CopiesSubjects}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the CI copy stream: %v", err)
	}
	if _, err := js.AddConsumer(cievidence.CopiesStream, &nats.ConsumerConfig{Durable: cievidence.CopiesDurable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: cievidence.CopiesSubjects}); err != nil {
		t.Fatalf("create the CI copy consumer: %v", err)
	}
	hold := testnats.StartReplyHold(t, url)
	operator, err := ConnectCIPurgeOperator([]string{hold.URL()}, "unused", "purge-native-unbounded", WithCIPurgeWaitUntil(clock.DeadlineAt(time.Time{}, false)))
	if err != nil {
		t.Fatalf("connect the operator: %v", err)
	}
	t.Cleanup(operator.Close)
	t.Cleanup(hold.Release)
	subject := "$JS.API.CONSUMER.INFO." + cievidence.CopiesStream + "." + cievidence.CopiesDurable
	held := hold.Hold(subject)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := operator.InspectCIPurge(ctx, 0)
		answered <- err
	}()
	testwait.Receive(t, "the native consumer-info reply to be withheld under explicit unbounded policy", held.Withheld())
	cancel()
	if err := testwait.Receive(t, "the native management request to preserve caller cancellation", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("native management after caller cancellation answered %v, want context.Canceled", err)
	}
}
