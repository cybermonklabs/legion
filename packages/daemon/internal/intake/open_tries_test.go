package intake

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// silentStream is a stream whose first silentGets reads of a consumer and first silentUpdates
// updates get no answer, as requests sent while a stream has no leader get none. An update that
// gets no answer lands where updateLands says so.
type silentStream struct {
	jetstream.Stream
	stored                    *jetstream.ConsumerInfo
	silentGets, silentUpdates int
	updateLands               bool
	gets, updates             int
}

func (s *silentStream) Consumer(ctx context.Context, _ string) (jetstream.Consumer, error) {
	s.gets++
	if s.gets <= s.silentGets {
		<-ctx.Done()
		return nil, ctx.Err()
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
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.stored = &jetstream.ConsumerInfo{Config: config}
	return infoConsumer{info: s.stored}, nil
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
			synctest.Test(t, func(t *testing.T) {
				config := jetstream.ConsumerConfig{
					Durable:       keptConsumerName("P"),
					FilterSubject: keptNoticeFilter("P"),
					AckPolicy:     jetstream.AckExplicitPolicy,
					AckWait:       time.Minute,
				}
				stale := config
				stale.FilterSubject, stale.DeliverPolicy = "notifications.envoy.kept.daemon.Q.>", jetstream.DeliverNewPolicy
				stream := &silentStream{stored: &jetstream.ConsumerInfo{Config: stale}, silentGets: row.silentGets, silentUpdates: row.silentUpdates, updateLands: row.updateLands}
				step, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				began := time.Now()
				consumer, err := openConsumer(step, nil, stream, nil, ConsumerSpec{}, nil, config, false)
				took := time.Since(began)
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
		})
	}
}

// Under a context with no deadline nothing would end the tries, so an open whose first request gets
// no answer returns at that try's limit.
func TestADurablesOpenUnderAnEndlessContextTriesOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		config := jetstream.ConsumerConfig{Durable: keptConsumerName("P")}
		stream := &silentStream{stored: &jetstream.ConsumerInfo{Config: config}, silentGets: 3}
		_, err := openConsumer(context.Background(), nil, stream, nil, ConsumerSpec{}, nil, config, false)
		if !errors.Is(err, context.DeadlineExceeded) || stream.gets != 1 {
			t.Errorf("the open = %v after %d reads of the consumer, want the first read's limit to end it", err, stream.gets)
		}
	})
}
