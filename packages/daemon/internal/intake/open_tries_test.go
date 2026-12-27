package intake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

type silentStream struct {
	jetstream.Stream
	clk                       *clocktest.Fake
	stored                    *jetstream.ConsumerInfo
	silentGets, silentUpdates int
	updateLands               bool
	gets, updates             int
}

func (s *silentStream) Consumer(ctx context.Context, _ string) (jetstream.Consumer, error) {
	s.gets++
	if s.gets <= s.silentGets {
		return nil, s.noAnswer(ctx)
	}
	if s.stored == nil {
		return nil, jetstream.ErrConsumerNotFound
	}
	return infoConsumer{info: s.stored}, nil
}

func (s *silentStream) UpdateConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	s.updates++
	if s.updates <= s.silentUpdates {
		if s.updateLands {
			s.stored = &jetstream.ConsumerInfo{Config: config}
		}
		return nil, s.noAnswer(ctx)
	}
	s.stored = &jetstream.ConsumerInfo{Config: config}
	return infoConsumer{info: s.stored}, nil
}

func (s *silentStream) noAnswer(ctx context.Context) error {
	s.clk.Advance(jetStreamTry)
	if ctx.Err() == nil {
		return errors.New("the request outlasts one try's limit")
	}
	return ctx.Err()
}

type infoConsumer struct {
	jetstream.Consumer
	info *jetstream.ConsumerInfo
}

func (c infoConsumer) CachedInfo() *jetstream.ConsumerInfo { return c.info }

// A JetStream request of a durable's open that gets no answer ends at its own try's limit and is
// asked again while the boot step's deadline lasts. An update whose answer was lost is settled by
// a read of the consumer, and sent again only where that read shows it did not land.
func TestADurablesOpenAsksAgainAfterATryThatGetsNoAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		silentGets, silentUpdates int
		updateLands               bool
		wantGets, wantUpdates     int
	}{
		{name: "an unanswered read of the consumer", silentGets: 1, wantGets: 2, wantUpdates: 1},
		{name: "an unanswered update that landed", silentUpdates: 1, updateLands: true, wantGets: 2, wantUpdates: 1},
		{name: "an unanswered update that did not land", silentUpdates: 1, wantGets: 2, wantUpdates: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Now())
			config := jetstream.ConsumerConfig{
				Durable:       keptConsumerName("P"),
				FilterSubject: keptNoticeFilter("P"),
				AckPolicy:     jetstream.AckExplicitPolicy,
				AckWait:       time.Minute,
			}
			stale := config
			stale.FilterSubject, stale.DeliverPolicy = "notifications.envoy.kept.daemon.Q.>", jetstream.DeliverNewPolicy
			stream := &silentStream{clk: clk, stored: &jetstream.ConsumerInfo{Config: stale}, silentGets: row.silentGets, silentUpdates: row.silentUpdates, updateLands: row.updateLands}
			step, cancel := clock.WithShownTimeout(clk, context.Background(), 30*time.Second)
			defer cancel()
			began := clk.Now()
			consumer, err := openConsumer(step, nil, stream, nil, ConsumerSpec{Clock: clk}, nil, config, false)
			took := clk.Now().Sub(began)
			if err != nil {
				t.Fatalf("the open = %v after %s, want the consumer once a later try is answered", err, took)
			}
			want := config
			want.DeliverPolicy = stale.DeliverPolicy
			if got := consumer.CachedInfo().Config; !consumerHolds(got, want) {
				t.Errorf("the open answered the consumer %+v, want %+v", got, want)
			}
			if stream.gets != row.wantGets || stream.updates != row.wantUpdates {
				t.Errorf("the open read the consumer %d times and updated it %d times, want %d and %d", stream.gets, stream.updates, row.wantGets, row.wantUpdates)
			}
			if took != jetStreamTry {
				t.Errorf("the open took %s, want one try's limit, %s, not the step's", took, jetStreamTry)
			}
		})
	}
}

// Under a context with no deadline nothing would end the tries, so an open whose first request gets
// no answer returns at that try's limit.
func TestADurablesOpenUnderAnEndlessContextTriesOnce(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	config := jetstream.ConsumerConfig{Durable: keptConsumerName("P")}
	stream := &silentStream{clk: clk, stored: &jetstream.ConsumerInfo{Config: config}, silentGets: 3}
	_, err := openConsumer(context.Background(), nil, stream, nil, ConsumerSpec{Clock: clk}, nil, config, false)
	if !errors.Is(err, context.DeadlineExceeded) || stream.gets != 1 {
		t.Errorf("the open = %v after %d reads of the consumer, want the first read's limit to end it", err, stream.gets)
	}
}
