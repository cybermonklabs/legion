package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func answerOnceArmed[T any](t *testing.T, clock *clocktest.Fake, name, armed string, want []time.Time, call func() T) T {
	t.Helper()
	answered := make(chan T, 1)
	go func() { answered <- call() }()
	var early T
	answeredEarly := false
	testwait.Until(t, fmt.Sprintf("%s, %v", armed, want), func() ([]time.Time, bool) {
		select {
		case early = <-answered:
			answeredEarly = true
			return nil, true
		default:
		}
		got := clock.Armed()
		return got, slices.Equal(got, want)
	})
	if answeredEarly {
		t.Fatalf("%s answered %+v before %s, %v", name, early, armed, want)
	}
	clock.Set(want[0])
	return testwait.Receive(t, fmt.Sprintf("%s's answer once the clock reached %v, the earliest deadline of %s", name, want[0], armed), answered)
}

type lagStandIn struct {
	jetstream.JetStream
	info          error
	getMsg        func(context.Context) (*jetstream.RawStreamMsg, error)
	slowFirstNone bool
	slowed        atomic.Bool
	uncounted     bool
}

func (s *lagStandIn) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return lagStandInStream{Stream: stream, standIn: s}, nil
}

type lagStandInStream struct {
	jetstream.Stream
	standIn *lagStandIn
}

func (s lagStandInStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	if s.standIn.info != nil {
		return nil, s.standIn.info
	}
	consumer, err := s.Stream.Consumer(ctx, name)
	if err != nil || !s.standIn.uncounted {
		return consumer, err
	}
	return uncountedConsumer{Consumer: consumer}, nil
}

type uncountedConsumer struct {
	jetstream.Consumer
}

func (c uncountedConsumer) CachedInfo() *jetstream.ConsumerInfo {
	info := *c.Consumer.CachedInfo()
	info.NumPending, info.NumAckPending = 0, 0
	return &info
}

func (s lagStandInStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if s.standIn.getMsg != nil {
		return s.standIn.getMsg(ctx)
	}
	message, err := s.Stream.GetMsg(ctx, seq, opts...)
	if s.standIn.slowFirstNone && errors.Is(err, jetstream.ErrMsgNotFound) && s.standIn.slowed.CompareAndSwap(false, true) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return message, err
}

func awaitWaiting(t *testing.T, stream jetstream.Stream, name string, n uint64) {
	t.Helper()
	requests, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	consumer, err := stream.Consumer(requests, name)
	if err != nil {
		t.Fatalf("read the %s consumer: %v", name, err)
	}
	var waiting uint64
	if testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		count, err := ConsumerWaiting(requests, consumer)
		if err != nil {
			t.Fatal(err)
		}
		if waiting = count; waiting > n {
			t.Fatalf("the server counts %d messages waiting for %s, more than the %d the row published", waiting, name, n)
		}
		return waiting == n
	}) {
		return
	}
	t.Fatalf("the server counts %d message(s) waiting for %s at the row's hang guard, want %d", waiting, name, n)
}

func ConsumerWaiting(requests context.Context, consumer jetstream.Consumer) (uint64, error) {
	info, err := consumer.Info(requests)
	if err != nil {
		return 0, fmt.Errorf("read the %s consumer's info: %w", consumer.CachedInfo().Name, err)
	}
	return info.NumPending + uint64(info.NumAckPending), nil
}

func lagNames(lags []ConsumerLag) []string {
	names := make([]string, len(lags))
	for i, lag := range lags {
		names[i] = lag.Name
	}
	return names
}
