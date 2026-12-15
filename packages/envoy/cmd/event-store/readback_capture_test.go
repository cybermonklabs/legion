//go:build unix

package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	readBackLength = 10000
	// publishInterval is the rate that cybermonklabs/legion#2362 ("Sizing of ENVOY_STREAM_MAX_BYTES")
	// measured for the captured families: 6,554 messages in 4,800 s, about 1.37 a second.
	publishInterval = 4800 * time.Second / 6554
	// captureBound is the longest a message may wait after its publish to be stored.
	captureBound = 60 * time.Second
)

// captureObserver watches the fake replica for the read-back's end, its own row covering the
// acknowledgement floor, and for each new message. It looks before each bus insert, when the
// replica has applied every earlier write of the writer and not that insert: a new message first
// found there was in the previous bus insert, which the replica applied before any write that
// followed it. So a message first found while the end is still unseen was stored before the
// read-back ended.
type captureObserver struct {
	replica *fakeReplica
	started chan struct{}
	start   sync.Once
	mu      sync.Mutex
	// startedAt, first and firstRows are the time, the own row and the stored bus rows at the
	// first bus insert.
	startedAt time.Time
	first     fakeCoverage
	firstRows int
	published map[string]publication
	pending   map[string]bool
	stored    map[string]storage
	ended     time.Time
}

// publication is when a new message's publish started, and whether the read-back had not ended
// once it returned.
type publication struct {
	at             time.Time
	duringReadBack bool
}

// storage is when a new message was first found stored, and whether the read-back's end was
// unseen then.
type storage struct {
	at        time.Time
	beforeEnd bool
}

func newCaptureObserver(replica *fakeReplica) *captureObserver {
	return &captureObserver{replica: replica, started: make(chan struct{}), published: map[string]publication{}, pending: map[string]bool{}, stored: map[string]storage{}}
}

func (o *captureObserver) beforeBusInsert(int) {
	o.observe()
	o.start.Do(func() {
		o.mu.Lock()
		o.startedAt, o.first, o.firstRows = time.Now(), o.replica.own(), o.replica.insertedRows()
		o.mu.Unlock()
		close(o.started)
	})
}

func (o *captureObserver) observe() {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	if len(o.pending) > 0 {
		raws := o.replica.raws()
		for raw := range o.pending {
			if raws[raw] > 0 {
				o.stored[raw] = storage{at: now, beforeEnd: o.ended.IsZero()}
				delete(o.pending, raw)
			}
		}
	}
	if o.ended.IsZero() && o.replica.own().Covered >= readBackLength {
		o.ended = now
	}
}

func (o *captureObserver) allStored() bool {
	o.observe()
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.pending) == 0
}

// publish publishes new-1, new-2, … at the measured rate from the first bus insert until a bus
// insert finds the read-back ended. A message is pending before its publish, so no bus insert can
// hold it before the observer looks for it.
func (o *captureObserver) publish(ctx context.Context, t *testing.T, js nats.JetStreamContext) {
	select {
	case <-o.started:
	case <-ctx.Done():
		return
	}
	tick := time.NewTicker(publishInterval)
	defer tick.Stop()
	for i := 1; ; i++ {
		raw := fmt.Sprintf("new-%d", i)
		at := time.Now()
		o.mu.Lock()
		ended := !o.ended.IsZero()
		if !ended {
			o.pending[raw] = true
		}
		o.mu.Unlock()
		if ended {
			return
		}
		if _, err := js.Publish("notifications.legion.p.state", []byte(raw)); err != nil {
			t.Errorf("publish %s: %v", raw, err)
			o.mu.Lock()
			delete(o.pending, raw)
			o.mu.Unlock()
			return
		}
		during := o.replica.own().Covered < readBackLength
		o.mu.Lock()
		o.published[raw] = publication{at: at, duringReadBack: during}
		o.mu.Unlock()
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

// acknowledgeAll acknowledges count messages through the writer's durable, as a writer does whose
// rows a restore of the store then takes away.
func acknowledgeAll(t *testing.T, js nats.JetStreamContext, count int) {
	t.Helper()
	sub, err := js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	for acknowledged := 0; acknowledged < count; {
		msgs, err := sub.Fetch(fetchBatch, nats.MaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("fetched %d of %d messages: %v", acknowledged, count, err)
		}
		for _, msg := range msgs {
			if err := msg.Ack(); err != nil {
				t.Fatal(err)
			}
		}
		acknowledged += len(msgs)
	}
	waitUntil(t, "the durable's acknowledgement floor at every message", 15*time.Second, func() bool {
		info, err := js.ConsumerInfo(streamName, "event-store")
		return err == nil && info.AckFloor.Stream == uint64(count) && info.NumAckPending == 0 && info.NumPending == 0
	})
}

// A read-back of 10,000 messages runs while messages are published at the measured rate. The serve
// loop stores each batch delivered between two read-back batches, so a message published during
// the read-back is stored before the read-back ends, and each new one within 60 s of its publish.
// On the fakes a whole read-back takes seconds, so the 60 s bound alone cannot fail a writer that
// reads the whole range back before it consumes; the assertion that the message is stored before
// the read-back ends fails it.
func TestMessagePublishedDuringAReadBackIsStoredBeforeItEnds(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "read-back-capture")
	cluster := newFakeCluster(t)
	first := cluster.replica("first")
	// The writer's first start, on an empty stream and store, creates the durable. The durable then
	// acknowledges 10,000 messages and the store is restored to its backup from before that start,
	// so the next start finds no coverage and reads back 1..10,000.
	empty := first.backup()
	firstStart := stepWriter(t, js, url, first)
	if err := firstStart.setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= readBackLength; i++ {
		if err := nc.Publish("notifications.legion.p.state", fmt.Appendf(nil, "old-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	acknowledgeAll(t, js, readBackLength)
	cluster.restore(empty)
	if own, rows := first.own(), first.insertedRows(); own != (fakeCoverage{}) || rows != 0 {
		t.Fatalf("the restored replica holds the own row %+v and %d inserted bus rows; want none of either: the case judges nothing", own, rows)
	}

	o := newCaptureObserver(first)
	first.onBusInsert(o.beforeBusInsert)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	published := make(chan struct{})
	go func() {
		defer close(published)
		o.publish(ctx, t, js)
	}()
	stop := startWriter(t, url, first)
	<-published
	waitUntil(t, "every new message stored", captureBound, o.allStored)
	stop()

	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ended.IsZero() {
		t.Fatalf("no bus insert found the read-back ended, an own row covering %d; the own row is %+v", readBackLength, first.own())
	}
	if o.firstRows != 0 || o.first.Covered != 0 || o.first.LastSeen != readBackLength {
		t.Fatalf("at the first bus insert the replica held %d bus rows and the own row %+v; want none and a row covering 0 that saw %d, so that insert is the first batch of a read-back of 1..%d: the case judges nothing", o.firstRows, o.first, readBackLength, readBackLength)
	}
	raws := first.raws()
	for i := 1; i <= readBackLength; i++ {
		if got := raws[fmt.Sprintf("old-%d", i)]; got != 1 {
			t.Fatalf("old-%d stored %d times, want once: the read-back of %d messages did not run; the case judges nothing", i, got, readBackLength)
		}
	}
	firstNew, ok := o.published["new-1"]
	if !ok || !firstNew.duringReadBack {
		t.Fatalf("new-1 published %+v (published %t); want it published while the read-back ran: the case judges nothing", firstNew, ok)
	}
	during, beforeEnd, slowest := 0, 0, time.Duration(0)
	for raw, p := range o.published {
		s := o.stored[raw]
		if p.duringReadBack {
			during++
			if s.beforeEnd {
				beforeEnd++
			}
		}
		slowest = max(slowest, s.at.Sub(p.at))
	}
	readBack := o.ended.Sub(o.startedAt)
	t.Logf("the read-back ran about %v; %d new messages were published during it, %d of them were stored before it ended; the slowest new message was found stored %v after its publish", readBack.Round(time.Millisecond), during, beforeEnd, slowest.Round(time.Millisecond))
	if s := o.stored["new-1"]; !s.beforeEnd {
		t.Fatalf("new-1, published during the read-back's first batch, was first found stored %v after its publish, after the read-back ended about %v after that batch; want it stored before the end: capture waited for the read-back", s.at.Sub(firstNew.at).Round(time.Millisecond), readBack.Round(time.Millisecond))
	}
	for raw, p := range o.published {
		if late := o.stored[raw].at.Sub(p.at); late > captureBound {
			t.Fatalf("%s was first found stored %v after its publish; want within %v", raw, late.Round(time.Millisecond), captureBound)
		}
	}
}
