package outbox

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type timedLaneScene struct {
	*laneScene
	clock    *clocktest.Fake
	delivery *events.LiveDelivery
}

func newTimedLaneScene(t *testing.T) timedLaneScene {
	t.Helper()
	fake := clocktest.New(time.Now().Truncate(time.Microsecond))
	scene := newLaneScene(t, bus.WithWindowClock(fake))
	scene.outbox.deps.Publisher = scene.client
	delivery := events.NewLiveDelivery(scene.registry, fake)
	scene.broker.TimeDeliveries(delivery)
	return timedLaneScene{laneScene: scene, clock: fake, delivery: delivery}
}

func (s timedLaneScene) commitNow(t *testing.T, written []model.Event) {
	t.Helper()
	s.broker.Committed(written...)
	s.delivery.SendLast(t.Context(), commitTimesTo{s.delivery})
}

func requireBusDeliveries(t *testing.T, registry *metrics.Registry, when string, count, seconds float64) {
	t.Helper()
	gotCount := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`)
	gotSeconds := metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`)
	if gotCount != count || gotSeconds != seconds {
		t.Fatalf("%s, %v deliveries of %v s in all are observed, want %v of %v s", when, gotCount, gotSeconds, count, seconds)
	}
	if untimed := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); untimed != 0 {
		t.Fatalf("%s, %v events are counted as untimed, want none", when, untimed)
	}
}

func TestEachEventThatALaneBatchPublishesIsTimedOnce(t *testing.T) {
	t.Parallel()
	scene := newTimedLaneScene(t)
	written := scene.append(t, 3, 0, 0, 0)
	scene.commitNow(t, written)
	scene.clock.Advance(3 * time.Second)

	scene.scan(t).await(t)

	scene.requireWindowCount(t, "batch", 1)
	scene.assertPublishedWithoutAttempts(t, written)
	requireBusDeliveries(t, scene.registry, "after the batch", 3, 3*3)
}

func TestALaneBatchRecordedAfterItsHoldWasLostIsTimedWhenItsEventsAreSentAgain(t *testing.T) {
	t.Parallel()
	scene := newTimedLaneScene(t)
	next := New(scene.outbox.deps)
	scene.outbox.deps.Publisher = takenOverPublisher{scene.client, func() { holdRow(t, scene.database, next.instance) }}
	uncopied := scene.append(t, 1, 0, 0, 0)
	copied := scene.appendCopied(t, minLaneBatch-1)
	written := slices.Concat(uncopied, copied)
	scene.commitNow(t, written)
	scene.clock.Advance(3 * time.Second)

	if end := scene.outbox.scan(t.Context(), unfenced{}); !end.fenced {
		t.Fatalf("the scan ended %+v, want it fenced by its record", end)
	}
	scene.requireWindowCount(t, "batch", 1)
	if at := publishedAt(t, scene.database, uncopied[0].ID); at != nil {
		t.Fatalf("event %d records published_at %v after the lost record, want no publication", uncopied[0].ID, at)
	}
	for _, event := range copied {
		if _, _, reached := eventState(t, scene.database, event.ID); !slices.Equal(reached, []string{laneReaderSubject()}) || publishedAt(t, scene.database, event.ID) != nil {
			t.Fatalf("event %d records %v reached and published_at %v, want its copy sent alone and no publication", event.ID, reached, publishedAt(t, scene.database, event.ID))
		}
	}
	requireBusDeliveries(t, scene.registry, "after the record that found the hold lost", 0, 0)

	scene.clock.Advance(4 * time.Second)
	if end := next.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the next holder's read of the events before its take ended %q", end)
	}
	if end := next.scan(t.Context(), unfenced{}); end != (scanEnd{}) {
		t.Fatalf("the next holder's scan ended %+v", end)
	}
	scene.assertPublishedWithoutAttempts(t, written)
	requireBusDeliveries(t, scene.registry, "after the next holder's record", minLaneBatch, minLaneBatch*7)
}

type timedLanePass struct {
	clock  *clocktest.Fake
	rig    timedRig
	sender *laneStateSender
	chain  *chain
	stop   context.CancelFunc
	done   chan struct{}
}

func newTimedLanePass() *timedLanePass {
	begin := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	p := &timedLanePass{clock: clocktest.New(begin), chain: laneStateChain("T-1"), done: make(chan struct{})}
	p.rig = newTimedRig(p.clock)
	p.rig.deps.LaneWindow = 200
	delivery := events.NewLiveDelivery(p.rig.registry, p.clock)
	p.rig.broker.TimeDeliveries(delivery)
	for _, send := range p.chain.sends {
		delivery.Heard(commitNotice(begin, send.event))
	}
	p.sender = &laneStateSender{batches: make(chan laneStateBatch, 1), clock: p.clock.Now, read: map[<-chan error]time.Time{}}
	return p
}

func (p *timedLanePass) start(t *testing.T, sender bus.Sender) laneStateBatch {
	t.Helper()
	var ctx context.Context
	ctx, p.stop = context.WithCancel(t.Context())
	go func() {
		defer close(p.done)
		sendChains(ctx, p.rig.deps, unfenced{}, uuid.Nil, sender, []*chain{p.chain}, func([]string) {})
	}()
	synctest.Wait()
	select {
	case batch := <-p.sender.batches:
		return batch
	default:
		t.Fatal("the pass never opened the lane's batch")
		return laneStateBatch{}
	}
}

func (p *timedLanePass) after(wait time.Duration) {
	synctest.Wait()
	p.clock.Advance(wait)
}

func (p *timedLanePass) requireTimes(t *testing.T, want []float64) {
	t.Helper()
	<-p.done
	sum := func() float64 { return metricValue(t, p.rig.registry, events.LiveDeliveryMetric+`_sum{path="bus"}`) }
	var took []float64
	for _, send := range p.chain.sends {
		if send.state != reached {
			continue
		}
		before := sum()
		p.rig.deps.observePublished([]*batchEvent{send.event}, closedEvents{ids: []int64{send.event.event.ID}}, p.sender)
		took = append(took, sum()-before)
	}
	if !slices.Equal(took, want) {
		t.Fatalf("the events that reached the bus are timed at %v s, want %v", took, want)
	}
	total := 0.0
	for _, seconds := range want {
		total += seconds
	}
	requireBusDeliveries(t, p.rig.registry, "after the pass", float64(len(want)), total)
}

func TestALaneBatchTimesEachEventToTheAnswerThatCoversIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		refusals []error
		answer   func(t *testing.T, p *timedLanePass, batch laneStateBatch)
		want     []float64
	}{
		{"two answers cover the batch", nil, func(_ *testing.T, p *timedLanePass, batch laneStateBatch) {
			p.after(2 * time.Second)
			p.sender.cover(batch, 2)
			p.after(3 * time.Second)
			batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
		}, []float64{2, 2, 5}},
		{"a refused event's stand-in goes in its place", []error{nil, bus.ErrRefused, nil}, func(t *testing.T, p *timedLanePass, batch laneStateBatch) {
			if p.chain.sends[1].standIn == nil {
				t.Fatal("setup: the refused event has no stand-in")
			}
			p.after(2 * time.Second)
			p.sender.cover(batch, 1)
			p.after(3 * time.Second)
			p.sender.cover(batch, 2)
			p.after(4 * time.Second)
			batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 3}
		}, []float64{2, 5, 9}},
		{"the batch stops, and its rest goes again alone", nil, func(t *testing.T, p *timedLanePass, batch laneStateBatch) {
			p.after(2 * time.Second)
			p.sender.cover(batch, 1)
			p.after(3 * time.Second)
			batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 1, Err: bus.ErrBatchStopped}
			p.after(time.Second)
			p.sender.give(p.sender.single(t, 0), nil)
			p.after(4 * time.Second)
			p.sender.give(p.sender.single(t, 1), nil)
		}, []float64{2, 6, 10}},
		{"the connection is lost with the rest unanswered", nil, func(_ *testing.T, p *timedLanePass, batch laneStateBatch) {
			p.after(2 * time.Second)
			p.sender.cover(batch, 1)
			p.after(3 * time.Second)
			batch.answer <- bus.BatchOutcome{Sent: 3, Stored: 1, Err: bus.ErrUnavailable}
		}, []float64{2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newTimedLanePass()
				p.sender.itemRefusals = row.refusals
				batch := p.start(t, p.sender)
				defer p.stop()
				row.answer(t, p, batch)
				p.requireTimes(t, row.want)
			})
		})
	}
}

type answeredAsItStops struct {
	*laneStateSender
	answer func()
}

func (s answeredAsItStops) Stop() {
	s.answer()
	s.laneStateSender.Stop()
}

func TestAnAnswerThatComesAsThePassStopsKeepsItsTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newTimedLanePass()
		var batch laneStateBatch
		batch = p.start(t, answeredAsItStops{p.sender, sync.OnceFunc(func() {
			p.sender.cover(batch, 1)
			batch.answer <- bus.BatchOutcome{Sent: 3, Err: context.Canceled}
		})})
		p.after(2 * time.Second)
		p.stop()
		p.requireTimes(t, []float64{2})
	})
}
