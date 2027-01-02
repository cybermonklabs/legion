package events

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/pglisten"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func deliverySample(t *testing.T, registry *metrics.Registry, sample string) float64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(LiveDeliveryMetric, LiveDeliveryBeforeStartMetric, LiveDeliveryUnstampedMetric, LiveDeliveryUntimedMetric, abandonedStampsMetric)), "\n") {
		if value, found := strings.CutPrefix(line, sample+" "); found {
			read, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return read
		}
	}
	return 0
}

func delivered(t *testing.T, registry *metrics.Registry, path DeliveryPath, le string) float64 {
	t.Helper()
	return deliverySample(t, registry, fmt.Sprintf(`%s_bucket{path=%q,le=%q}`, LiveDeliveryMetric, string(path), le))
}

func abandoned(t *testing.T, registry *metrics.Registry, reason string) float64 {
	t.Helper()
	return deliverySample(t, registry, fmt.Sprintf(`%s{reason=%q}`, abandonedStampsMetric, reason))
}

type stampLine struct {
	mu     sync.Mutex
	down   bool
	silent chan struct{}
	heard  []*LiveDelivery
	sends  chan int
}

func (l *stampLine) Exec(ctx context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if silent := l.silent; silent != nil {
		l.mu.Unlock()
		defer l.mu.Lock()
		l.sends <- len(args[0].([]string))
		select {
		case <-ctx.Done():
			return pgconn.CommandTag{}, ctx.Err()
		case <-silent:
			return pgconn.CommandTag{}, errors.New("the connection ended")
		}
	}
	defer func() { l.sends <- len(args[0].([]string)) }()
	if l.down {
		return pgconn.CommandTag{}, errors.New("the database is down")
	}
	for _, payload := range args[0].([]string) {
		for _, delivery := range l.heard {
			delivery.Heard(payload)
		}
	}
	return pgconn.CommandTag{}, nil
}

func (l *stampLine) answerNothing(until chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silent = until
}

func (l *stampLine) cut(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
}

type deliveryRig struct {
	clock   *clocktest.Fake
	writer  *Broker
	written *metrics.Registry
	reader  *LiveDelivery
	read    *metrics.Registry
	line    *stampLine
	stop    context.CancelFunc
	stopped chan struct{}
	writing *LiveDelivery
}

func newDeliveryRig(t *testing.T, bound int) *deliveryRig {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	rig := &deliveryRig{clock: fake, writer: NewBroker(), written: metrics.New(), read: metrics.New(), stopped: make(chan struct{})}
	rig.writing, rig.reader = NewLiveDelivery(rig.written, fake), NewLiveDelivery(rig.read, fake)
	rig.writing.bound, rig.reader.bound = bound, bound
	rig.writer.TimeDeliveries(rig.writing)
	rig.line = &stampLine{heard: []*LiveDelivery{rig.reader}, sends: make(chan int, 1000)}
	rig.reader.Listening()
	ctx, stop := context.WithCancel(context.Background())
	rig.stop = stop
	go func() {
		defer close(rig.stopped)
		rig.writing.Run(ctx, rig.line)
	}()
	t.Cleanup(rig.end)
	return rig
}

func (r *deliveryRig) end() {
	r.stop()
	<-r.stopped
}

func (r *deliveryRig) send(t *testing.T, after time.Duration) {
	t.Helper()
	r.clock.AwaitArmedAt(t, "the sender's next send", r.clock.Now().Add(after))
	r.clock.Advance(after)
	testwait.Receive(t, "the commit times to be sent", r.line.sends)
}

func TestALiveDeliveryIsObservedAtItsTimeSinceTheCommit(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, liveDeliveryBound)
	for _, path := range DeliveryPaths {
		if started, text := fmt.Sprintf("%s_count{path=%q} 0\n", LiveDeliveryMetric, string(path)), string(rig.read.Text(LiveDeliveryMetric)); !strings.Contains(text, started) {
			t.Errorf("before any delivery the scrape lacks %q:\n%s", started, text)
		}
	}
	created := rig.clock.Now()
	rig.writer.Publish(model.Event{ID: 1, Type: "issue.created", CreatedAt: created})
	rig.reader.Delivered(DeliveredSocket, 1, created, time.Time{}, rig.clock.Now().Add(40*time.Millisecond))
	if got := delivered(t, rig.read, DeliveredSocket, "+Inf"); got != 0 {
		t.Fatalf("a delivery whose commit time has not come was observed %g times", got)
	}
	rig.send(t, stampSendEvery)
	if got := delivered(t, rig.read, DeliveredSocket, "0.05") - delivered(t, rig.read, DeliveredSocket, "0.025"); got != 1 {
		t.Errorf("the 40 ms delivery is in its bucket %g times, want once\n%s", got, rig.read.Text(LiveDeliveryMetric))
	}

	rig.writer.Committed(model.Event{ID: 2, Type: "issue.created", CreatedAt: created})
	committed := rig.clock.Now()
	rig.send(t, stampSendEvery)
	rig.reader.Delivered(DeliveredBus, 2, created, time.Time{}, committed.Add(7*time.Second))
	if got := delivered(t, rig.read, DeliveredBus, "7.5") - delivered(t, rig.read, DeliveredBus, "5"); got != 1 {
		t.Errorf("the 7 s delivery is in its bucket %g times, want once\n%s", got, rig.read.Text(LiveDeliveryMetric))
	}
	for _, path := range DeliveryPaths {
		if got := delivered(t, rig.read, path, "+Inf"); got != 1 {
			t.Errorf("the path %s holds %g deliveries, want 1", path, got)
		}
	}
}

func TestTheEventsOfOneWriteShareItsCommitTime(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	written := []model.Event{
		{ID: 1, Type: "issue.created", CreatedAt: start}, {ID: 2, Type: "comment.created", CreatedAt: start}, {ID: 3, Type: "issue.updated", CreatedAt: start},
	}
	for _, row := range []struct {
		name    string
		publish func(*Broker)
		slowest float64
	}{
		{"one write of three events", func(broker *Broker) { broker.Publish(written...) }, 3},
		{"one write published after more work", func(broker *Broker) {
			at := broker.CommitReturned()
			broker.CommitReturned()
			broker.PublishAt(at, written...)
		}, 3},
		{"three writes of one event", func(broker *Broker) {
			for _, event := range written {
				broker.Publish(event)
			}
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake, reading := clocktest.New(start), start.Add(-time.Second)
			writing := NewLiveDelivery(metrics.New(), clocktest.WithNow(fake, func() time.Time {
				reading = reading.Add(time.Second)
				return reading
			}))
			registry := metrics.New()
			reader := NewLiveDelivery(registry, fake)
			broker := NewBroker()
			broker.TimeDeliveries(writing)
			row.publish(broker)
			writing.SendLast(context.Background(), &stampLine{heard: []*LiveDelivery{reader}, sends: make(chan int, 1)})
			for _, event := range written {
				reader.Delivered(DeliveredBus, event.ID, start, time.Time{}, start.Add(4*time.Second))
			}
			if got := delivered(t, registry, DeliveredBus, "+Inf"); got != 3 {
				t.Fatalf("%g deliveries were observed, want 3", got)
			}
			if got := delivered(t, registry, DeliveredBus, "4") - delivered(t, registry, DeliveredBus, "3"); got != row.slowest {
				t.Errorf("%g deliveries took the 4 s since the first commit, want %g\n%s", got, row.slowest, registry.Text(LiveDeliveryMetric))
			}
		})
	}
}

func TestADeliveryFromBeforeItsCommitTimeIsNotAFastOne(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	committed := fake.Now()
	within, before := committed.Add(-clockAllowance), committed.Add(-clockAllowance-time.Microsecond)
	stamp := func(id int64) string {
		return fmt.Sprintf("[[%d,%d,%d]]", committed.UnixMicro(), id, before.UnixMicro())
	}
	delivery.Heard(stamp(1))
	delivery.Delivered(DeliveredSocket, 1, before, time.Time{}, within)
	delivery.Delivered(DeliveredSocket, 1, before, time.Time{}, before)
	delivery.Delivered(DeliveredBus, 2, before, time.Time{}, before)
	delivery.Heard(stamp(2))
	if all, fast := delivered(t, registry, DeliveredSocket, "+Inf"), delivered(t, registry, DeliveredSocket, "0.005"); all != 1 || fast != 1 {
		t.Errorf("%g socket deliveries are observed and %g are within 5 ms, want the one within the allowance", all, fast)
	}
	if got := delivered(t, registry, DeliveredBus, "+Inf"); got != 0 {
		t.Errorf("%g bus deliveries are observed, want none", got)
	}
	for _, path := range DeliveryPaths {
		if got := deliverySample(t, registry, fmt.Sprintf(`%s{path=%q,reason="before_commit"}`, LiveDeliveryUntimedMetric, string(path))); got != 1 {
			t.Errorf("%g deliveries on the path %s are counted as before their commit, want 1", got, path)
		}
	}
}

func TestADeliveryWithNoCommitTimeCanFailALimitAndNeverPassOne(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	began := fake.Now()
	delivery.Listening()
	delivery.Delivered(DeliveredSocket, 1, began, time.Time{}, began)
	delivery.Delivered(DeliveredSocket, 2, began.Add(-3*time.Second), time.Time{}, began.Add(time.Second))
	fake.Advance(stampWait - time.Nanosecond)
	delivery.Listening()
	delivery.giveUpOverdue()
	if got := delivered(t, registry, DeliveredSocket, "+Inf"); got != 0 {
		t.Fatalf("%g deliveries were observed within the minute their commit times have", got)
	}
	fake.Advance(time.Nanosecond)
	delivery.giveUpOverdue()
	if got := delivered(t, registry, DeliveredSocket, "+Inf") - delivered(t, registry, DeliveredSocket, "60"); got != 1 {
		t.Errorf("%g deliveries are above 60 s, want the one whose commit time was lost\n%s", got, registry.Text(LiveDeliveryMetric))
	}
	if got := delivered(t, registry, DeliveredSocket, "4") - delivered(t, registry, DeliveredSocket, "3"); got != 1 {
		t.Errorf("%g deliveries are between 3 and 4 s, want the one timed from created_at\n%s", got, registry.Text(LiveDeliveryMetric))
	}
	if got := deliverySample(t, registry, LiveDeliveryBeforeStartMetric+`{path="socket"}`); got != 1 {
		t.Errorf("%g deliveries are counted as from before the start, want 1", got)
	}
	if got := deliverySample(t, registry, LiveDeliveryUnstampedMetric+`{path="socket"}`); got != 1 {
		t.Errorf("%g deliveries are counted as without a commit time, want 1", got)
	}
	if len(delivery.events) != 0 || len(delivery.mentioned) != 0 || delivery.waiting != 0 {
		t.Errorf("after the minute %d events, %d mentions and %d deliveries are still held", len(delivery.events), len(delivery.mentioned), delivery.waiting)
	}
}

func TestAnEventFromBeforeTheStartWithNoCommitTime(t *testing.T) {
	t.Parallel()
	listened := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, row := range []struct {
		name                            string
		path                            DeliveryPath
		created, subscribed             time.Time
		replays, beforeStart, unstamped float64
		above, within                   string
	}{
		{"created before its page subscribed", DeliveredSocket, listened.Add(-3 * time.Minute), listened.Add(time.Second), 1, 0, 0, "", ""},
		{"created after its page subscribed", DeliveredSocket, listened.Add(-3 * time.Second), listened.Add(-4 * time.Second), 0, 1, 0, "4", "5"},
		{"created before the start, on the bus", DeliveredBus, listened.Add(-3 * time.Second), time.Time{}, 0, 1, 0, "4", "5"},
		{"created after the start", DeliveredSocket, listened.Add(time.Second), listened.Add(2 * time.Second), 0, 0, 1, "60", "+Inf"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake, registry := clocktest.New(listened), metrics.New()
			delivery := NewLiveDelivery(registry, fake)
			delivery.Listening()
			fake.Advance(2 * time.Second)
			delivery.Delivered(row.path, 1, row.created, row.subscribed, fake.Now())
			fake.Advance(stampWait)
			delivery.giveUpOverdue()
			path := fmt.Sprintf(`{path=%q}`, string(row.path))
			if got := deliverySample(t, registry, LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`); got != row.replays {
				t.Errorf("%g deliveries are counted as replays, want %g", got, row.replays)
			}
			if got := deliverySample(t, registry, LiveDeliveryBeforeStartMetric+path); got != row.beforeStart {
				t.Errorf("%g deliveries are counted as from before the start, want %g", got, row.beforeStart)
			}
			if got := deliverySample(t, registry, LiveDeliveryUnstampedMetric+path); got != row.unstamped {
				t.Errorf("%g deliveries are counted as without a commit time, want %g", got, row.unstamped)
			}
			if got := delivered(t, registry, row.path, "+Inf"); got != 1-row.replays {
				t.Errorf("%g deliveries are observed, want %g\n%s", got, 1-row.replays, registry.Text(LiveDeliveryMetric))
			}
			if row.above == "" {
				return
			}
			if got := delivered(t, registry, row.path, row.within) - delivered(t, registry, row.path, row.above); got != 1 {
				t.Errorf("%g deliveries took between %s and %s s, want 1\n%s", got, row.above, row.within, registry.Text(LiveDeliveryMetric))
			}
		})
	}
}

func TestACommitTimeThatComesAfterTheMinuteCountsAsNone(t *testing.T) {
	t.Parallel()
	fake, registry := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.Listening()
	committed := fake.Now()
	delivery.Delivered(DeliveredSocket, 1, committed, time.Time{}, committed)
	fake.Advance(stampWait + 2*time.Second)
	delivery.Heard(fmt.Sprintf("[[%d,1,%d]]", committed.UnixMicro(), committed.UnixMicro()))
	if fast, lost := delivered(t, registry, DeliveredSocket, "60"), deliverySample(t, registry, LiveDeliveryUnstampedMetric+`{path="socket"}`); fast != 0 || lost != 1 {
		t.Errorf("%g deliveries are timed from a commit time that came after 62 s and %g are counted as without one, want 0 and 1", fast, lost)
	}
}

func TestEachDeliveryOfAnEventWaitsAMinuteOfItsOwn(t *testing.T) {
	t.Parallel()
	fake, registry := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.Listening()
	committed := fake.Now()
	const stamped, lost = 1, 2
	deliver := func(path DeliveryPath) {
		delivery.Delivered(path, stamped, committed, time.Time{}, fake.Now())
		delivery.Delivered(path, lost, committed, time.Time{}, fake.Now())
	}
	unstamped := func(path DeliveryPath) float64 {
		return deliverySample(t, registry, fmt.Sprintf(`%s{path=%q}`, LiveDeliveryUnstampedMetric, string(path)))
	}
	deliver(DeliveredBus)
	fake.Advance(40 * time.Second)
	deliver(DeliveredSocket)
	fake.Advance(stampWait - 40*time.Second)
	delivery.giveUpOverdue()
	if first, second := unstamped(DeliveredBus), unstamped(DeliveredSocket); first != 2 || second != 0 {
		t.Fatalf("a minute after the first deliveries %g of them and %g of the second ones are given up, want 2 and 0", first, second)
	}
	fake.Advance(30 * time.Second)
	delivery.Heard(fmt.Sprintf("[[%d,%d,%d]]", committed.UnixMicro(), stamped, committed.UnixMicro()))
	if got := delivered(t, registry, DeliveredSocket, "60") - delivered(t, registry, DeliveredSocket, "30"); got != 1 {
		t.Errorf("%g deliveries are timed from the commit time that came 50 s after them, want 1\n%s", got, registry.Text(LiveDeliveryMetric))
	}
	fake.Advance(30 * time.Second)
	delivery.giveUpOverdue()
	if got := unstamped(DeliveredSocket); got != 1 || delivery.waiting != 0 || len(delivery.mentioned) != 0 {
		t.Errorf("%g of the second deliveries are given up, %d deliveries wait and %d events are due, want 1, 0 and 0", got, delivery.waiting, len(delivery.mentioned))
	}
}

func TestADeliveryThatWaitsAtTheLastSendIsGivenUp(t *testing.T) {
	t.Parallel()
	for _, down := range []bool{false, true} {
		t.Run(fmt.Sprintf("the database down %t", down), func(t *testing.T) {
			t.Parallel()
			fake, registry := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), metrics.New()
			delivery, broker := NewLiveDelivery(registry, fake), NewBroker()
			broker.TimeDeliveries(delivery)
			delivery.Listening()
			at := fake.Now()
			broker.Committed(model.Event{ID: 1, Type: "issue.created", CreatedAt: at})
			delivery.Delivered(DeliveredSocket, 2, at, time.Time{}, at)
			delivery.SendLast(context.Background(), &stampLine{down: down, sends: make(chan int, 1)})
			if lost, all := deliverySample(t, registry, LiveDeliveryUnstampedMetric+`{path="socket"}`), delivered(t, registry, DeliveredSocket, "+Inf"); lost != 1 || all != 1 || delivery.waiting != 0 {
				t.Errorf("after the last send %g deliveries are counted as without a commit time, %g are observed and %d still wait, want 1, 1 and 0", lost, all, delivery.waiting)
			}
		})
	}
}

func TestTheUnsentCommitTimesStayBounded(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, 3)
	created := rig.clock.Now()
	rig.line.cut(true)
	commit := func(ids ...int64) {
		for _, id := range ids {
			rig.writer.Publish(model.Event{ID: id, Type: "issue.created", CreatedAt: created})
		}
	}
	held := func() int {
		rig.writing.mu.Lock()
		defer rig.writing.mu.Unlock()
		return len(rig.writing.unsent)
	}
	commit(1, 2, 3, 4, 5)
	rig.send(t, stampSendEvery)
	commit(6)
	if got, full := held(), abandoned(t, rig.written, "backlog_full"); got != 3 || full != 3 {
		t.Fatalf("6 commits past a bound of 3 hold %d commit times and count %g as abandoned, want 3 and 3", got, full)
	}
	rig.line.cut(false)
	rig.send(t, stampSendRetry)
	at := rig.clock.Now()
	for id := range int64(3) {
		rig.reader.Delivered(DeliveredSocket, id+1, created, time.Time{}, at)
	}
	if got := delivered(t, rig.read, DeliveredSocket, "1.5"); got != 3 {
		t.Errorf("%g deliveries found their commit times after the database answered again, want 3", got)
	}

	rig.clock.AwaitArmedAt(t, "the sender's next send", at.Add(stampSendEvery))
	rig.line.cut(true)
	commit(7, 8)
	rig.end()
	rig.writing.SendLast(context.Background(), rig.line)
	if got := abandoned(t, rig.written, "shutdown"); got != 2 {
		t.Errorf("%g commit times are counted as abandoned at shutdown, want 2", got)
	}
}

func TestTheLastCommitTimesAreSentAtShutdown(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, liveDeliveryBound)
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	rig.line.answerNothing(over)
	committed := rig.clock.Now()
	rig.writer.Publish(model.Event{ID: 1, Type: "issue.created", CreatedAt: committed})
	rig.send(t, stampSendEvery)
	rig.stop()
	testwait.Receive(t, "the sender to end with its context", rig.stopped)

	rig.line.answerNothing(nil)
	rig.writing.SendLast(context.Background(), rig.line)
	rig.reader.Delivered(DeliveredSocket, 1, committed, time.Time{}, committed)
	if got := delivered(t, rig.read, DeliveredSocket, "0.005"); got != 1 {
		t.Errorf("%g deliveries found the commit time sent at shutdown, want 1", got)
	}
	if got := abandoned(t, rig.written, "shutdown"); got != 0 {
		t.Errorf("%g commit times are counted as abandoned, want 0", got)
	}
}

func TestTheWaitingDeliveriesStayBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.bound = 2
	at := fake.Now()
	delivery.Delivered(DeliveredBus, 1, at, time.Time{}, at)
	delivery.Delivered(DeliveredBus, 1, at, time.Time{}, at)
	delivery.Delivered(DeliveredBus, 1, at, time.Time{}, at)
	if got := delivered(t, registry, DeliveredBus, "+Inf"); got != 1 || delivery.waiting != 2 {
		t.Fatalf("3 deliveries at a bound of 2: %g observed and %d waiting, want 1 and 2", got, delivery.waiting)
	}
	delivery.Heard(`[[1,2,1],[1,3,1]]`)
	delivery.Heard(`[[1`)
	if len(delivery.events) != 2 || len(delivery.mentioned) != 2 || delivery.waiting != 0 {
		t.Errorf("3 events at a bound of 2: %d events, %d mentions and %d deliveries held, want 2, 2 and 0", len(delivery.events), len(delivery.mentioned), delivery.waiting)
	}
	if above := delivered(t, registry, DeliveredBus, "+Inf") - delivered(t, registry, DeliveredBus, "60"); above != 3 {
		t.Errorf("%g deliveries are above 60 s, want all 3", above)
	}
}

func TestCommitTimesReachAnotherProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registry := metrics.New()
	reader := NewLiveDelivery(registry, clock.Real())
	listening := make(chan struct{})
	hub := &pglisten.Hub{Owner: "test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, "live-delivery-test")
	}}
	hub.Handle(CommitStampsChannel, reader.Heard)
	hub.OnConnected(func() { reader.Listening(); close(listening) })
	ctx, stop := context.WithCancel(context.Background())
	var loops sync.WaitGroup
	defer loops.Wait()
	defer stop()
	loops.Go(func() { hub.Run(ctx) })
	testwait.Receive(t, "the second process to listen", listening)

	broker, writing := NewBroker(), NewLiveDelivery(metrics.New(), clock.Real())
	broker.TimeDeliveries(writing)
	loops.Go(func() { writing.Run(ctx, database.Pool) })
	const written = 2*stampsPerNotice + 1
	created := time.Now()
	committed := make([]model.Event, written)
	for i := range committed {
		committed[i] = model.Event{ID: int64(9_000_000_000_000_000_000) + int64(i), Type: "issue.created", CreatedAt: created}
	}
	broker.Committed(committed...)
	at := time.Now().Add(20 * time.Second)
	for _, event := range committed {
		reader.Delivered(DeliveredSocket, event.ID, created, time.Time{}, at)
	}
	testwait.Until(t, "each delivery to be timed from its commit", func() (string, bool) {
		timed := delivered(t, registry, DeliveredSocket, "30") - delivered(t, registry, DeliveredSocket, "15")
		return fmt.Sprintf("%g of %d", timed, written), timed == written
	})
}

func TestANoticeThatHoldsAMalformedStampTimesNothing(t *testing.T) {
	t.Parallel()
	committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	created := committed.Add(-time.Minute)
	at, born := committed.UnixMicro(), created.UnixMicro()
	own := fmt.Sprintf("[%d,1,%d]", at, born)
	for name, notice := range map[string]string{
		"no commit time":               fmt.Sprintf("[[null,1,%d]]", born),
		"no event":                     fmt.Sprintf("[[%d,null,%d]]", at, born),
		"no created_at":                fmt.Sprintf("[[%d,1,null]]", at),
		"no stamp":                     "[null]",
		"a stamp of two":               fmt.Sprintf("[[%d,1]]", at),
		"a stamp of four":              fmt.Sprintf("[[%d,1,%d,9]]", at, born),
		"a commit time of 0":           fmt.Sprintf("[[0,1,%d]]", born),
		"a commit time below 0":        fmt.Sprintf("[[-1,1,%d]]", born),
		"a fraction":                   fmt.Sprintf("[[1.5,1,%d]]", born),
		"text":                         fmt.Sprintf(`[["%d",1,%d]]`, at, born),
		"a good stamp and a bad one":   fmt.Sprintf("[%s,[null,2,%d]]", own, born),
		"a good stamp and a short one": fmt.Sprintf("[%s,[%d,2]]", own, at),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			delivery := NewLiveDelivery(registry, clocktest.New(committed))
			delivery.Heard(notice)
			if len(delivery.events) != 0 {
				t.Errorf("the notice %s left %d events, want none", notice, len(delivery.events))
			}
			delivery.Heard("[" + own + "]")
			delivery.Delivered(DeliveredBus, 1, created, time.Time{}, committed.Add(2*time.Second))
			if all, sum := delivered(t, registry, DeliveredBus, "+Inf"), deliverySample(t, registry, LiveDeliveryMetric+`_sum{path="bus"}`); all != 1 || sum != 2 {
				t.Errorf("%v deliveries of %v s in all are observed after the event's own stamp, want one of 2 s", all, sum)
			}
		})
	}
}
