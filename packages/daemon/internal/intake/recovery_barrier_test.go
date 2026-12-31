package intake

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func sourceNow(t *testing.T, consumers *Consumers) DispatchSource {
	t.Helper()
	names := consumers.dispatchConsumers()
	infos := make([]*jetstream.ConsumerInfo, len(names))
	for i, name := range names {
		info, err := consumers.consumerInfo(testwait.Context(t), name)
		if err != nil {
			t.Fatalf("read the Dispatch consumer %s: %v", name, err)
		}
		infos[i] = info
	}
	return dispatchSource(consumers.selections.Load(), infos...)
}

func barrierNow(t *testing.T, consumers *Consumers, sequence uint64) RecoveryBarrier {
	t.Helper()
	return BarrierAt(sourceNow(t, consumers), int64(sequence))
}

func after(barrier RecoveryBarrier, more int64) RecoveryBarrier {
	return BarrierAt(barrier.source, barrier.sequence+more)
}

func TestWorkHeldBehindTwoSourcesWaitsForNoSequenceOfEither(t *testing.T) {
	t.Parallel()
	at := func(source DispatchSource, floor int64) DispatchConsumerPosition {
		return DispatchConsumerPosition{AckFloorStream: floor, Source: source}
	}
	idle := DispatchConsumerPosition{Idle: true, Source: "a"}
	for _, row := range []struct {
		name           string
		barrier        RecoveryBarrier
		reached, short []DispatchConsumerPosition
	}{
		{"nothing is held", NoBarrier(), []DispatchConsumerPosition{{}, at("a", 0)}, nil},
		{"the zero value", RecoveryBarrier{}, nil, []DispatchConsumerPosition{{}, {Idle: true}, at("a", 9), idle}},
		{"a sequence without a source", BarrierAt("", 0), nil, []DispatchConsumerPosition{{}, {Idle: true}, at("", 9)}},
		{"sequence zero of a source", BarrierAt("a", 0), []DispatchConsumerPosition{at("a", 0), idle}, []DispatchConsumerPosition{{}, {Idle: true}, at("b", 9)}},
		{"two sequences of one source, the later one read first", BarrierAt("a", 5).Join(BarrierAt("a", 3)), []DispatchConsumerPosition{at("a", 5), idle}, []DispatchConsumerPosition{at("a", 4)}},
		{"the first hold", NoBarrier().Join(BarrierAt("a", 3)), []DispatchConsumerPosition{at("a", 3)}, []DispatchConsumerPosition{at("a", 2)}},
		{"two sources", BarrierAt("a", 5).Join(BarrierAt("b", 3)), nil, []DispatchConsumerPosition{at("a", 9), at("b", 9), idle}},
		{"a source after two", BarrierAt("a", 5).Join(BarrierAt("b", 3)).Join(BarrierAt("b", 4)), nil, []DispatchConsumerPosition{at("b", 9)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, position := range row.reached {
				if !position.Reached(row.barrier) {
					t.Errorf("%+v does not reach the barrier %s, want it to", position, row.barrier)
				}
			}
			for _, position := range row.short {
				if position.Reached(row.barrier) {
					t.Errorf("%+v reaches the barrier %s, want it not to", position, row.barrier)
				}
			}
		})
	}
}

const captureIssueSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"

type earlierCreation struct {
	consumerNaming
	by time.Duration
}

func (n earlierCreation) info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := n.consumerNaming.info(ctx, name)
	if err != nil {
		return nil, err
	}
	shown := *info
	shown.Created = info.Created.Add(-n.by)
	return &shown, nil
}

func remakeStream(ctx context.Context, js jetstream.JetStream, stream jetstream.Stream, consumer jetstream.ConsumerConfig) error {
	if err := js.DeleteStream(ctx, notificationStream); err != nil {
		return err
	}
	if _, err := js.CreateStream(ctx, stream.CachedInfo().Config); err != nil {
		return err
	}
	_, err := js.CreateConsumer(ctx, notificationStream, consumer)
	return err
}

func TestATargetOfAnEarlierStreamCoversNothingOfTheOneThatReplacesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		clock time.Duration
	}{
		{"the new consumer's creation is later", 0},
		{"the server that made the new consumer is an hour behind", time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			served, stream := testJetStream(t)
			masked := &lagStandIn{JetStream: served}
			spec := consumerSpec(&lockedBuffer{})
			clock := clocktest.New(time.Now())
			spec.Clock = clock
			consumers := openLagConsumers(t, masked, migratedPool(t), spec)
			t.Cleanup(consumers.Close)
			old := barrierNow(t, consumers, 100)
			if position, err := consumers.DispatchPosition(ctx, old); err != nil || !position.Reached(old) {
				t.Fatalf("control: the quiet consumer's position = %+v, %v, want coverage through %s", position, err, old)
			}

			config := dispatchConsumerConfig(spec, nil)
			if err := remakeStream(ctx, served, stream, config); err != nil {
				t.Fatal(err)
			}
			consumers.names = earlierCreation{consumers.names, row.clock}
			masked.uncounted = true
			if position, err := consumers.DispatchPosition(ctx, old); err != nil || position.Reached(old) || position.CoveredThrough >= old.sequence {
				t.Fatalf("the new consumer's position = %+v, %v, want it not to reach a target of the earlier one", position, err)
			}
			empty, err := consumers.DispatchTarget(ctx)
			if err != nil || empty.sequence != 0 || empty.source == old.source {
				t.Fatalf("the target on the empty stream = %+v, %v, want sequence 0 of another source than %q", empty, err, old.source)
			}
			beyond := after(empty, 100)
			for _, barrier := range []RecoveryBarrier{empty, beyond} {
				if position, err := consumers.DispatchPosition(ctx, barrier); err != nil || !position.Reached(barrier) {
					t.Fatalf("control: the position on the empty stream = %+v, %v, want coverage through %s", position, err, barrier)
				}
			}

			first := publish(t, served, captureIssueSubject, nil)
			event := after(empty, int64(first.Sequence))
			for _, barrier := range []RecoveryBarrier{event, beyond} {
				position, err := consumers.DispatchPosition(ctx, barrier)
				if err != nil || position.Reached(barrier) || position.CoveredThrough >= event.sequence {
					t.Fatalf("the position asked for %s with event %d stored and not counted = %+v, %v, want it short of that event", barrier, first.Sequence, position, err)
				}
				clock.Set(clock.Now().Add(dispatchCoverageRetry))
			}

			durable, err := served.Consumer(ctx, notificationStream, config.Durable)
			if err != nil {
				t.Fatal(err)
			}
			message, err := durable.Next(jetstream.FetchContext(ctx))
			if err != nil {
				t.Fatal(err)
			}
			if err := message.DoubleAck(ctx); err != nil {
				t.Fatal(err)
			}
			for _, barrier := range []RecoveryBarrier{event, beyond} {
				if position, err := consumers.DispatchPosition(ctx, barrier); err != nil || !position.Reached(barrier) {
					t.Errorf("the position asked for %s once the event is handled = %+v, %v, want it reached", barrier, position, err)
				}
			}
		})
	}
}

func TestOnlyAChangeOfTheRankProjectsThatTookEffectMovesTheSource(t *testing.T) {
	t.Parallel()
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped %t", scoped), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js := testnats.JetStream(t)
			testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			spec := consumerSpec(&lockedBuffer{})
			spec.Scoped = scoped
			consumers := openLagConsumers(t, js, migratedPool(t), spec)
			t.Cleanup(consumers.Close)
			target, err := consumers.DispatchTarget(ctx)
			if err != nil {
				t.Fatal(err)
			}
			reached := func() bool {
				t.Helper()
				position, err := consumers.DispatchPosition(ctx, target)
				if err != nil {
					t.Fatal(err)
				}
				return position.Reached(target)
			}
			if !scoped {
				ended, end := context.WithCancel(ctx)
				end()
				if err := consumers.SetRankProjects(ended, []string{"ACME"}); err == nil {
					t.Fatal("control: the change of the rank projects took effect, want it to fail")
				}
				if !reached() {
					t.Error("a change of the rank projects that failed left no position for a target read before it")
				}
			}
			if err := consumers.SetRankProjects(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if !reached() {
				t.Error("the same rank projects set again left no position for a target read before that")
			}
			if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
				t.Fatal(err)
			}
			if reached() {
				t.Error("a position read with other rank projects reaches a target read before the change")
			}
		})
	}
}

type afterReads struct {
	consumerNaming
	left atomic.Int32
	run  func()
}

func (n *afterReads) info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := n.consumerNaming.info(ctx, name)
	if n.left.Add(-1) == 0 {
		n.run()
	}
	return info, err
}

func TestAReadThatSeesTwoConsumersGivesNoTargetAndNoPosition(t *testing.T) {
	t.Parallel()
	target := func(ctx context.Context, c *Consumers) error { _, err := c.DispatchTarget(ctx); return err }
	position := func(ctx context.Context, c *Consumers) error {
		_, err := c.DispatchPosition(ctx, NoBarrier())
		return err
	}
	reconcile := func(ctx context.Context, c *Consumers) error { _, _, err := c.ReconcileDispatch(ctx); return err }
	for _, row := range []struct {
		name   string
		scoped bool
		reads  func(lanes int) int
		read   func(context.Context, *Consumers) error
	}{
		{"a target", false, func(int) int { return 1 }, target},
		{"a target and its position", false, func(int) int { return 2 }, reconcile},
		{"a scoped target", true, func(lanes int) int { return lanes }, target},
		{"a scoped position", true, func(lanes int) int { return lanes }, position},
		{"a scoped target and its position", true, func(lanes int) int { return 2 * lanes }, reconcile},
	} {
		for _, change := range []struct {
			name string
			run  func(context.Context, *Consumers) error
			want error
		}{
			{"a consumer is made again", func(ctx context.Context, c *Consumers) error {
				name := dispatchConsumerName(c.spec.Project)
				old, err := c.js.Consumer(ctx, notificationStream, name)
				if err != nil {
					return err
				}
				if err := c.js.DeleteConsumer(ctx, notificationStream, name); err != nil {
					return err
				}
				_, err = c.js.CreateConsumer(ctx, notificationStream, old.CachedInfo().Config)
				return err
			}, errDispatchConsumersChanged},
			{"the rank projects change", func(ctx context.Context, c *Consumers) error { return c.SetRankProjects(ctx, []string{"ACME"}) }, errDispatchFiltersChanged},
		} {
			t.Run(row.name+", "+change.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				js := testnats.JetStream(t)
				testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
				spec := consumerSpec(&lockedBuffer{})
				spec.Scoped = row.scoped
				consumers := openLagConsumers(t, js, migratedPool(t), spec)
				t.Cleanup(consumers.Close)
				if err := row.read(ctx, consumers); err != nil {
					t.Fatalf("control: the read of unchanged consumers = %v", err)
				}
				hook := &afterReads{consumerNaming: consumers.names, run: func() {
					if err := change.run(ctx, consumers); err != nil {
						t.Errorf("%s: %v", change.name, err)
					}
				}}
				hook.left.Store(int32(row.reads(len(consumers.dispatchConsumers()))))
				consumers.names = hook
				err := row.read(ctx, consumers)
				if hook.left.Load() > 0 {
					t.Fatalf("control: the read ended before the change, with %d reads left", hook.left.Load())
				}
				if !errors.Is(err, change.want) {
					t.Errorf("the read = %v, want %v", err, change.want)
				}
			})
		}
	}
}

type lostAnswer struct {
	lose   atomic.Bool
	expire func()
}

func (l *lostAnswer) after(ctx context.Context, err error) error {
	if err == nil && l.lose.CompareAndSwap(true, false) {
		l.expire()
		return ctx.Err()
	}
	return err
}

type lostCreate struct {
	jetstream.JetStream
	answer *lostAnswer
}

func (j lostCreate) CreateConsumer(ctx context.Context, stream string, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	consumer, err := j.JetStream.CreateConsumer(ctx, stream, config)
	return consumer, j.answer.after(ctx, err)
}

type lostOpen struct {
	consumerNaming
	answer *lostAnswer
}

func (n lostOpen) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	consumer, err := n.consumerNaming.open(ctx, config)
	return consumer, n.answer.after(ctx, err)
}

func TestADispatchReaderMadeAgainWithoutAnAnswerAsksForRecovery(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh names %t", fresh), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			js, stream, _ := freshJetStream(t)
			answer := &lostAnswer{}
			var served jetstream.JetStream = lostCreate{js, answer}
			spec := consumerSpec(&lockedBuffer{})
			physical := func() string { return dispatchConsumerName(spec.Project) }
			if fresh {
				cutover(t, pool, consumernames.CutoverDone)
				served, spec = js, freshSpec(t, &lockedBuffer{}, js)
				physical = func() string { return currentName(t, pool, dispatchConsumerName(spec.Project)) }
			}
			clock := clocktest.New(time.Now())
			spec.Clock = clock
			var asked atomic.Int64
			spec.DispatchGap = func() { asked.Add(1) }
			consumers := openLagConsumers(t, served, pool, spec)
			t.Cleanup(consumers.Close)
			if fresh {
				consumers.names = lostOpen{consumers.names, answer}
			}
			if err := stream.DeleteConsumer(ctx, physical()); err != nil {
				t.Fatal(err)
			}
			attempt, end := clock.WithTimeout(ctx, 5*time.Second)
			defer end()
			answer.expire = func() {
				clock.Advance(5 * time.Second)
				<-attempt.Done()
			}
			answer.lose.Store(true)
			if err := consumers.SetRankProjects(attempt, []string{"ACME"}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("control: the attempt whose answer comes after its deadline = %v, want the deadline", err)
			}
			if _, err := stream.Consumer(ctx, physical()); err != nil {
				t.Fatalf("control: NATS did not make the reader again: %v", err)
			}
			before := asked.Load()
			if err := consumers.SetRankProjects(attempt, []string{"ACME"}); err == nil {
				t.Fatal("control: an attempt after its deadline succeeded")
			}
			if got := asked.Load() - before; got != 0 {
				t.Fatalf("an attempt that failed asked for recovery %d times, want none before the reader is known to exist", got)
			}
			for range 2 {
				if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
					t.Fatal(err)
				}
			}
			if got := asked.Load() - before; got != 1 {
				t.Errorf("a reader made again without an answer asked for recovery %d times once it was found, want once", got)
			}
		})
	}
}

func TestADispatchReaderMadeAgainWhileTheDaemonRunsAsksForRecovery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		fresh, saved bool
	}{
		{"a fixed name", false, false},
		{"a fixed name with a saved place", false, true},
		{"a fresh name", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := migratedPool(t)
			js, stream, _ := freshJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			physical := func(*testing.T, *pgxpool.Pool) string { return dispatchConsumerName(spec.Project) }
			if row.fresh {
				cutover(t, pool, consumernames.CutoverDone)
				spec = freshSpec(t, &lockedBuffer{}, js)
				physical = func(t *testing.T, pool *pgxpool.Pool) string {
					return currentName(t, pool, dispatchConsumerName(spec.Project))
				}
			}
			var asked atomic.Int64
			spec.DispatchGap = func() { asked.Add(1) }
			spec.HandoffIssue = func(_ context.Context, _ IssueHint, complete func(error)) bool { complete(nil); return true }
			consumers := openLagConsumers(t, js, pool, spec)
			t.Cleanup(consumers.Close)
			if row.saved {
				if _, err := pool.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, 1, now())`, dispatchConsumerName(spec.Project)); err != nil {
					t.Fatal(err)
				}
			}
			if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
				t.Fatal(err)
			}
			before := asked.Load()
			if err := consumers.SetRankProjects(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if got := asked.Load() - before; got != 0 {
				t.Fatalf("control: an update of the running reader asked for recovery %d times, want none", got)
			}
			if err := stream.DeleteConsumer(ctx, physical(t, pool)); err != nil {
				t.Fatal(err)
			}
			reconnects := js.Conn().Stats().Reconnects
			if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
				t.Fatal(err)
			}
			if got := asked.Load() - before; got != 1 {
				t.Errorf("the reader made again asked for recovery %d times, want once", got)
			}
			if js.Conn().Status() != nats.CONNECTED || js.Conn().Stats().Reconnects != reconnects {
				t.Error("control: the connection broke, which asks for recovery by itself")
			}
		})
	}
}
