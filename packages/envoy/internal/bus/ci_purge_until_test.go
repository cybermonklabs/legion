package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIPurgeRequestsKeepTheConstructedWallGiveUp(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	subject := "$JS.API.STREAM.INFO." + cievidence.CopiesStream
	relay := testnats.StartUnansweredRelayOn(t, url, subject)
	hold := testnats.StartReplyHold(t, relay.URL())
	constructed := time.Now()
	giveUp := constructed.Add(5 * time.Second)
	operator, err := bus.ConnectCIPurgeOperator([]string{hold.URL()}, "unused", "purge-until", bus.WithCIPurgeWaitUntil(clock.DeadlineAt(giveUp, true)))
	if err != nil {
		t.Fatalf("connect the operator: %v", err)
	}
	t.Cleanup(operator.Close)
	t.Cleanup(hold.Release)
	held := hold.Hold(subject)
	invoked := time.Now()
	answered := make(chan error, 1)
	go func() {
		_, err := operator.InspectCIPurge(testwait.Context(t), 0)
		answered <- err
	}()
	testwait.Receive(t, "the operator's stream-info reply to be withheld", held.Withheld())
	t.Logf("constructed=%s invoked=%s G=%s held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), subject)
	observed, cancel := context.WithDeadline(testwait.Context(t), giveUp.Add(time.Second))
	defer cancel()
	select {
	case err := <-answered:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("inspect with a held reply answered %v, want context.DeadlineExceeded", err)
		}
	case <-observed.Done():
		t.Fatal("the operator's withheld stream-info request did not end at its constructed wall give-up")
	}
	if time.Now().Before(giveUp) {
		t.Fatal("the operator request ended before its wall give-up")
	}
	relay.Arm(0)
	if _, err := operator.InspectCIPurge(testwait.Context(t), 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inspect after the same give-up answered %v, want context.DeadlineExceeded", err)
	}
	if sent := relay.Sent(); sent != 0 {
		t.Fatalf("inspect after give-up sent %d native requests, want none", sent)
	}
	t.Logf("constructed=%s invoked=%s G=%s returned=%s held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano), subject)
}

func TestCIPurgeUnboundedRequestKeepsEarlierCancellation(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	operator, err := bus.ConnectCIPurgeOperator([]string{hold.URL()}, "unused", "purge-unbounded", bus.WithCIPurgeWaitUntil(clock.DeadlineAt(time.Time{}, false)))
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
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open setup JetStream: %v", err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: cievidence.CopiesStream, Subjects: []string{cievidence.CopiesSubjects}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the CI copy stream: %v", err)
	}
	if _, err := js.AddConsumer(cievidence.CopiesStream, &nats.ConsumerConfig{Durable: cievidence.CopiesDurable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: cievidence.CopiesSubjects}); err != nil {
		t.Fatalf("create the CI copy consumer: %v", err)
	}
	hold := testnats.StartReplyHold(t, url)
	constructed := time.Now()
	operator, err := bus.ConnectCIPurgeOperator([]string{hold.URL()}, "unused", "purge-native-unbounded", bus.WithCIPurgeWaitUntil(clock.DeadlineAt(time.Time{}, false)))
	if err != nil {
		t.Fatalf("connect the operator: %v", err)
	}
	t.Cleanup(operator.Close)
	t.Cleanup(hold.Release)
	subject := "$JS.API.CONSUMER.INFO." + cievidence.CopiesStream + "." + cievidence.CopiesDurable
	held := hold.Hold(subject)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	invoked := time.Now()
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
	t.Logf("constructed=%s invoked=%s G=unbounded held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), subject)
}
