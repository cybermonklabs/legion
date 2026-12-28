package intake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type silentStream struct {
	jetstream.Stream
	asked, moved              chan struct{}
	stored                    *jetstream.ConsumerInfo
	answeredGets              int
	silentGets, silentUpdates int
	updateLands               bool
	settling                  error
	gets, updates             int
	silentCreates             int
	createLands               bool
	creates                   []jetstream.ConsumerConfig
}

func (s *silentStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	s.gets++
	if s.gets > s.answeredGets && s.gets <= s.answeredGets+s.silentGets {
		return nil, s.noAnswer(ctx)
	}
	if s.updates > 0 && s.settling != nil {
		return nil, s.settling
	}
	if s.stored == nil || s.stored.Config.Durable != name {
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

func (s *silentStream) CreateConsumer(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	s.creates = append(s.creates, config)
	if len(s.creates) <= s.silentCreates {
		if s.createLands {
			s.stored = &jetstream.ConsumerInfo{Config: config}
		}
		return nil, s.noAnswer(ctx)
	}
	s.stored = &jetstream.ConsumerInfo{Config: config}
	return infoConsumer{info: s.stored}, nil
}

func (s *silentStream) noAnswer(ctx context.Context) error {
	s.asked <- struct{}{}
	<-s.moved
	if ctx.Err() == nil {
		return errors.New("the request outlasts one try's limit")
	}
	return ctx.Err()
}

type opened struct {
	consumer jetstream.Consumer
	err      error
}

func openThroughSilence(t *testing.T, ctx context.Context, clk *clocktest.Fake, stream *silentStream, config jetstream.ConsumerConfig, unanswered int) opened {
	t.Helper()
	return throughSilence(t, clk, stream, unanswered, func() opened {
		consumer, err := openConsumer(ctx, nil, stream, nil, ConsumerSpec{Clock: clk}, nil, config, false)
		return opened{consumer, err}
	})
}

func throughSilence[T any](t *testing.T, clk *clocktest.Fake, stream *silentStream, unanswered int, call func() T) T {
	t.Helper()
	stream.asked, stream.moved = make(chan struct{}), make(chan struct{})
	done := make(chan T, 1)
	go func() { done <- call() }()
	for range unanswered {
		testwait.Receive(t, "a request that gets no answer", stream.asked)
		clk.Advance(jetStreamTry)
		stream.moved <- struct{}{}
	}
	return testwait.Receive(t, "the open, once one try's limit has passed for each unanswered request", done)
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
		updateLands, listed       bool
		wantGets, wantUpdates     int
	}{
		{name: "an unanswered read of the consumer", silentGets: 1, wantGets: 2, wantUpdates: 1},
		{name: "an unanswered update that landed", silentUpdates: 1, updateLands: true, wantGets: 2, wantUpdates: 1},
		{name: "an unanswered update that did not land", silentUpdates: 1, wantGets: 2, wantUpdates: 2},
		{name: "an unanswered update of a consumer that holds the filter as a list", silentUpdates: 1, listed: true, wantGets: 2, wantUpdates: 2},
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
			if row.listed {
				stale.FilterSubject, stale.FilterSubjects = "", []string{config.FilterSubject}
			}
			stream := &silentStream{stored: &jetstream.ConsumerInfo{Config: stale}, silentGets: row.silentGets, silentUpdates: row.silentUpdates, updateLands: row.updateLands}
			step, cancel := clock.WithShownTimeout(clk, context.Background(), 30*time.Second)
			defer cancel()
			got := openThroughSilence(t, step, clk, stream, config, row.silentGets+row.silentUpdates)
			if got.err != nil {
				t.Fatalf("the open = %v, want the consumer once a later try is answered", got.err)
			}
			want := config
			want.DeliverPolicy = stale.DeliverPolicy
			if held := got.consumer.CachedInfo().Config; !consumerHolds(held, want) {
				t.Errorf("the open answered the consumer %+v, want %+v", held, want)
			}
			if stream.gets != row.wantGets || stream.updates != row.wantUpdates {
				t.Errorf("the open read the consumer %d times and updated it %d times, want %d and %d", stream.gets, stream.updates, row.wantGets, row.wantUpdates)
			}
		})
	}
}

// A durable that starts at a sequence is created as every other is: a create that gets no answer is
// settled by a read of the consumer, and sent again at the same sequence only where that read shows
// it did not land.
func TestACreateAtAStartSequenceThatGetsNoAnswerIsSentAgainAtThatSequence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	for _, row := range []struct {
		name        string
		lands       bool
		wantCreates int
	}{
		{name: "it did not land", wantCreates: 2},
		{name: "it landed", lands: true, wantCreates: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Now())
			config := jetstream.ConsumerConfig{
				Durable:       consumernames.DaemonConsumerName("P", consumernames.DaemonPrivateWake),
				AckPolicy:     jetstream.AckExplicitPolicy,
				AckWait:       time.Minute,
				DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
				OptStartSeq:   42,
			}
			stream := &silentStream{silentCreates: 1, createLands: row.lands}
			step, cancel := clock.WithShownTimeout(clk, context.Background(), 30*time.Second)
			defer cancel()
			got := throughSilence(t, clk, stream, 1, func() opened {
				consumer, err := openConsumer(step, nil, stream, pool, ConsumerSpec{Clock: clk, Project: "P"}, &remadeFailures{}, config, false)
				return opened{consumer, err}
			})
			if got.err != nil {
				t.Fatalf("the open = %v, want the consumer once a later request is answered", got.err)
			}
			if held := got.consumer.CachedInfo().Config; !consumerHolds(held, config) {
				t.Errorf("the open answered the consumer %+v, want %+v", held, config)
			}
			if len(stream.creates) != row.wantCreates {
				t.Errorf("the open sent %d creates, want %d", len(stream.creates), row.wantCreates)
			}
			for _, sent := range stream.creates {
				if sent.OptStartSeq != config.OptStartSeq || sent.DeliverPolicy != config.DeliverPolicy {
					t.Errorf("a create starts by policy %v at %d, want at sequence %d", sent.DeliverPolicy, sent.OptStartSeq, config.OptStartSeq)
				}
			}
		})
	}
}

// A scoped daemon's open reads the lane itself and the consumer the lane starts after, and each of
// those reads is asked again as the open's others are.
func TestAScopedLanesSeedAsksAgainAfterAReadThatGetsNoAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		answeredGets int
	}{
		{name: "the read of the lane"},
		{name: "the read of the consumer it starts after", answeredGets: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Now())
			before := natsgrant.DaemonConsumer{Name: WakeConsumerName("P"), Filter: legionWakeSubject}
			stream := &silentStream{answeredGets: row.answeredGets, silentGets: 1, stored: &jetstream.ConsumerInfo{
				Config: jetstream.ConsumerConfig{Durable: before.Name}, AckFloor: jetstream.SequenceInfo{Stream: 41}}}
			consumers := &Consumers{spec: ConsumerSpec{Clock: clk, Names: consumernames.ModeFixed}, names: &fixedNaming{stream: stream}}
			config := jetstream.ConsumerConfig{Durable: consumernames.DaemonConsumerName("P", consumernames.DaemonPrivateWake)}
			step, cancel := clock.WithShownTimeout(clk, context.Background(), 30*time.Second)
			defer cancel()
			if err := throughSilence(t, clk, stream, 1, func() error { return consumers.seedScopedLane(step, &config, before) }); err != nil {
				t.Fatalf("the seed = %v, want the lane's start once a later try is answered", err)
			}
			if config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || config.OptStartSeq != 42 || stream.gets != 3 {
				t.Errorf("the lane starts by policy %v at %d after %d reads, want at sequence 42 after 3", config.DeliverPolicy, config.OptStartSeq, stream.gets)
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
	stream := &silentStream{stored: &jetstream.ConsumerInfo{Config: config}, silentGets: 3}
	got := openThroughSilence(t, context.Background(), clk, stream, config, 1)
	if !errors.Is(got.err, context.DeadlineExceeded) || stream.gets != 1 {
		t.Errorf("the open = %v after %d reads of the consumer, want the first read's limit to end it", got.err, stream.gets)
	}
}
