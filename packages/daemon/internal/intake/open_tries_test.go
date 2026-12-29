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

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type silentStream struct {
	jetstream.Stream
	asked, moved              chan struct{}
	stored                    *jetstream.ConsumerInfo
	answeredGets              int
	silentGets, silentUpdates int
	silentCreates             int
	updateLands               bool
	settling                  error
	gets, updates, creates    int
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
	s.creates++
	if s.creates <= s.silentCreates {
		return nil, s.noAnswer(ctx)
	}
	s.stored = &jetstream.ConsumerInfo{Config: config}
	return infoConsumer{info: s.stored}, nil
}

// silentStreamRead answers its first silent reads of a stream with no answer, on the asks of the
// silentStream it holds, and later reads with a stream info of no identity.
type silentStreamRead struct {
	jetstream.JetStream
	stream        *silentStream
	silent, reads int
}

func (j *silentStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	j.reads++
	if j.reads <= j.silent {
		return nil, j.stream.noAnswer(ctx)
	}
	return infoStream{info: &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: name}}}, nil
}

type infoStream struct {
	jetstream.Stream
	info *jetstream.StreamInfo
}

func (s infoStream) CachedInfo() *jetstream.StreamInfo { return s.info }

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
		consumer, err := openConsumer(ctx, nil, stream, nil, ConsumerSpec{Clock: clk}, nil, config)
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

// The project wake durable is created on a path of its own, after its committed boundary. Its read
// of the stream and its create are asked again after a try that gets no answer, as each other
// request of a durable's open is.
func TestAProjectWakeCreateAsksAgainAfterATryThatGetsNoAnswer(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t))
	for _, row := range []struct {
		name                       string
		silentReads, silentCreates int
		wantReads, wantCreates     int
	}{
		{name: "an unanswered read of the stream", silentReads: 1, wantReads: 2, wantCreates: 1},
		{name: "an unanswered create that did not land", silentCreates: 1, wantReads: 1, wantCreates: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Now())
			spec := ConsumerSpec{Project: "P", Clock: clk, WakeTrustFile: "wake-trust.json"}
			config := jetstream.ConsumerConfig{Durable: "legion-go-P-wake-project%2", FilterSubject: "private.P.notifications.legion.p.wake",
				AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Minute, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: 8}
			stream := &silentStream{silentCreates: row.silentCreates}
			js := &silentStreamRead{stream: stream, silent: row.silentReads}
			step, cancel := clock.WithShownTimeout(clk, context.Background(), 30*time.Second)
			defer cancel()
			got := throughSilence(t, clk, stream, row.silentReads+row.silentCreates, func() opened {
				consumer, err := openConsumer(step, js, stream, pool, spec, &remadeFailures{}, config)
				return opened{consumer, err}
			})
			if got.err != nil {
				t.Fatalf("the open = %v, want the project wake durable once a later try is answered", got.err)
			}
			if held := got.consumer.CachedInfo().Config; !consumerHolds(held, config) {
				t.Errorf("the open created %+v, want %+v", held, config)
			}
			if js.reads != row.wantReads || stream.creates != row.wantCreates {
				t.Errorf("the open read the stream %d times and created the durable %d times, want %d and %d",
					js.reads, stream.creates, row.wantReads, row.wantCreates)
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
