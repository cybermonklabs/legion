//go:build testhooks

package cistore

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestVerifyWatchEndEndsBothWatchesWhileEitherStopStalls(t *testing.T) {
	t.Parallel()
	for _, stalled := range []string{verifyRequestKeys, readRequestKeys} {
		t.Run(stalled, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			openStore(t, conn)
			release := make(chan struct{})
			var released sync.Once
			defer released.Do(func() { close(release) })
			stops := map[string]*requestWatchStop{}
			for _, keys := range []string{verifyRequestKeys, readRequestKeys} {
				stop := &requestWatchStop{entered: make(chan struct{}), stopped: make(chan struct{})}
				if keys == stalled {
					stop.release = release
				}
				stops[keys] = stop
			}
			writer := dispatchWriter(t, conn, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(kv.Legacy(), heldRequestWatchStops{KeyValue: kv.WatchHandle(), stops: stops}, kv.Streams())
			}))
			if _, err := writer.VerifyRequests(testwait.Context(t)); err != nil {
				t.Fatalf("start the verify watch: %v", err)
			}
			if _, err := writer.ReadRequests(testwait.Context(t)); err != nil {
				t.Fatalf("start the read watch: %v", err)
			}

			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			ended := make(chan struct{})
			go func() {
				writer.requests.End(ctx)
				close(ended)
			}()
			select {
			case <-stops[stalled].entered:
			case <-ctx.Done():
				t.Fatalf("the stalled %s watch's stop never began within the caller's deadline: %v", stalled, ctx.Err())
			}
			for keys, stop := range stops {
				if keys == stalled {
					continue
				}
				select {
				case <-stop.stopped:
					if err := ctx.Err(); err != nil {
						t.Fatalf("the healthy %s watch closed only after the caller's deadline while %s stalled: %v", keys, stalled, err)
					}
					if stop.err != nil {
						t.Fatalf("the healthy %s watch's stop failed: %v", keys, stop.err)
					}
				case <-ctx.Done():
					t.Fatalf("the healthy %s watch did not close within the caller's deadline while %s stalled: %v", keys, stalled, ctx.Err())
				}
			}
			select {
			case <-ended:
				t.Fatal("End returned before the stalled stop completed or the caller's deadline ended")
			default:
			}
			cancel()
			testwait.Receive(t, "End to return when the caller cancels despite the stalled stop", ended)
			released.Do(func() { close(release) })
			testwait.Receive(t, "the released stop to delete its consumer", stops[stalled].stopped)
			if err := stops[stalled].err; err != nil {
				t.Fatalf("the stalled %s watch's stop failed after release: %v", stalled, err)
			}
		})
	}
}

type stalledScans struct {
	jetstream.KeyValue
	mu      sync.Mutex
	watched int
}

func (s *stalledScans) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	s.mu.Lock()
	s.watched++
	s.mu.Unlock()
	watcher, err := s.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		for range watcher.Updates() {
		}
	}()
	return stalledWatcher{KeyWatcher: watcher, updates: updates}, nil
}

func (s *stalledScans) watches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watched
}

type stalledWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w stalledWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// If this test fails because it is brittle, delete it.
func TestARereadLoopOverStalledScansBacksOff(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openVerifyingStore(t, conn, verifyFake())
	base := dispatchWriter(t, conn).store.kv()
	stalled := &stalledScans{KeyValue: base.WatchHandle()}
	waits := &fakeWaits{}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	requests := newVerifyWatch(t)
	requests.options = append(waits.options(), kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0))

	listWhileStalled(t, requests, bus.NewKeyValue(base.Legacy(), stalled, base.Streams()), waits)

	var rereads []time.Duration
	for n := 1; n <= 3; n++ {
		timedOut := waits.idle(t, n)
		clock.advance(timedOut.d)
		timedOut.fire()
		reread := waits.reread(t, n)
		rereads = append(rereads, reread.d)
		reread.fire()
	}
	waits.idle(t, 4)
	if want := []time.Duration{verifyRereads.Wait(0), verifyRereads.Wait(1), verifyRereads.Wait(2)}; !slices.Equal(rereads, want) {
		t.Fatalf("the re-reads of the stalled scans waited %v, want verifyRereads' first three waits %v", rereads, want)
	}
	if got := stalled.watches(); got != 4 {
		t.Fatalf("the verify requests were watched %d times, want 4: the first read and three re-reads", got)
	}
}

type watchCount struct {
	jetstream.KeyValue
	asked   atomic.Int32
	mu      sync.Mutex
	stopped int
}

func (w *watchCount) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	w.asked.Add(1)
	watcher, err := w.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return &countedWatcher{
		KeyWatcher: watcher,
		onStop: func() {
			w.mu.Lock()
			w.stopped++
			w.mu.Unlock()
		},
	}, nil
}

func (w *watchCount) count() int { return int(w.asked.Load()) }

func (w *watchCount) waitStopped(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d watch(es) stopped", n), func() (int, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.stopped, w.stopped >= n
	})
}

type countedWatcher struct {
	jetstream.KeyWatcher
	once   sync.Once
	onStop func()
}

func (w *countedWatcher) Stop() error {
	err := w.KeyWatcher.Stop()
	w.once.Do(w.onStop)
	return err
}

type observeDoneCtx struct {
	context.Context
	once    sync.Once
	entered chan struct{}
}

func (c *observeDoneCtx) markEntered() {
	c.once.Do(func() { close(c.entered) })
}

func (c *observeDoneCtx) Done() <-chan struct{} {
	c.markEntered()
	return c.Context.Done()
}

const (
	natsGoModule            = "github.com/nats-io/nats.go"
	natsGoVersion           = "v1.56.1-0.20261214110948-3817e088bf1f"
	natsFirstHeartbeatCheck = 10 * time.Second
)

func assertNatsGoHeartbeatBound(t *testing.T) {
	t.Helper()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("debug.ReadBuildInfo returned no build info to check github.com/nats-io/nats.go version")
	}
	found := ""
	for _, dep := range info.Deps {
		if dep.Path == natsGoModule {
			found = dep.Version
			if dep.Replace != nil {
				found = dep.Replace.Path + " " + dep.Replace.Version
			}
			break
		}
	}
	if found != natsGoVersion {
		t.Fatalf("dependency %s is %q, not %s from which natsFirstHeartbeatCheck (%v) was read; re-read orderedHeartbeatsInterval and hbcThresh in nats.go js.go and update natsGoVersion and natsFirstHeartbeatCheck",
			natsGoModule, found, natsGoVersion, natsFirstHeartbeatCheck)
	}
	if kvwatch.BackoffScanIdleTimeout >= natsFirstHeartbeatCheck {
		t.Fatalf("kvwatch.BackoffScanIdleTimeout (%v) is not shorter than nats.go's first ordered-consumer heartbeat check (%v): nats.go would remake a stalled read's consumer from the stream's first sequence before the watcher retires it",
			kvwatch.BackoffScanIdleTimeout, natsFirstHeartbeatCheck)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStalledVerifyReadMakesNoConsumerUntilItsReread(t *testing.T) {
	t.Parallel()
	assertNatsGoHeartbeatBound(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), stalledRequestSHA)
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	verifyFilter := ".$KV." + bus.CIStateBucket + "." + verifyRequestKeys

	relayed := testnats.Connect(t, droppingDeliveries(t, testnats.URL(t)))
	t.Cleanup(relayed.Close)
	base := dispatchWriter(t, relayed).store.kv()
	watches := &watchCount{KeyValue: base.WatchHandle()}
	handle := bus.NewKeyValue(base.Legacy(), watches, base.Streams())
	waits := &fakeWaits{}
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	requests := newVerifyWatch(t)
	var repaired atomic.Bool
	requests.now = func() time.Time {
		repaired.Store(true)
		return clock.Now()
	}
	requests.options = append(waits.options(), kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0))

	var seen []testnats.ConsumerCreate
	takeCreates := func() int {
		for _, create := range creates.Take(t) {
			if strings.HasSuffix(create.Subject, verifyFilter) {
				seen = append(seen, create)
			}
		}
		return len(seen)
	}

	firstCtx, cancelFirst := context.WithCancel(testwait.Context(t))
	defer cancelFirst()
	firstDone := make(chan listAnswer, 1)
	go func() {
		listed, err := requests.list(firstCtx, handle)
		firstDone <- listAnswer{listed: listed, err: err}
	}()
	timedOut := waits.idle(t, 1)
	if timedOut.d != kvwatch.BackoffScanIdleTimeout {
		t.Fatalf("the stalled read armed a %v scan idle wait, want kvwatch.BackoffScanIdleTimeout (%v)", timedOut.d, kvwatch.BackoffScanIdleTimeout)
	}
	testwait.Until(t, "the first consumer create of a watch of the verify requests", func() (int, bool) {
		n := takeCreates()
		return n, n >= 1
	})
	if err := relayed.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the relayed connection after the first consumer create: %v", err)
	}
	cancelFirst()
	if got := testwait.Receive(t, "the first listing over the stalled read to return", firstDone); got.err == nil {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (listed %+v, consumer creates %+v)", got.listed, seen)
	}

	clock.advance(timedOut.d)
	timedOut.fire()
	reread := testwait.Until(t, "re-read 1's wait", func() (fakeWait, bool) {
		if requests.watcher.Following() {
			t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (consumer creates %+v)", seen)
		}
		waits.mu.Lock()
		defer waits.mu.Unlock()
		if len(waits.rereads) < 1 {
			return fakeWait{}, false
		}
		return waits.rereads[0], true
	})
	watches.waitStopped(t, 1)

	repaired.Store(false)
	betweenBase, cancelBetween := context.WithCancel(testwait.Context(t))
	defer cancelBetween()
	betweenCtx := &observeDoneCtx{Context: betweenBase, entered: make(chan struct{})}
	betweenDone := make(chan listAnswer, 1)
	go func() {
		defer betweenCtx.markEntered()
		listed, err := requests.list(betweenCtx, handle)
		betweenDone <- listAnswer{listed: listed, err: err}
	}()
	testwait.Receive(t, "the listing while the re-read waits to check the watcher", betweenCtx.entered)
	if repaired.Load() {
		testwait.Until(t, "the repair's read to arm its scan idle wait", func() (int, bool) {
			waits.mu.Lock()
			n := len(waits.idles)
			waits.mu.Unlock()
			return n, n >= 2 || len(betweenDone) > 0
		})
	}
	cancelBetween()
	if got := testwait.Receive(t, "the listing while the re-read waits to return", betweenDone); got.err == nil {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (listed %+v, consumer creates %+v)", got.listed, seen)
	}

	reread.fire()
	asked := 0
	testwait.Until(t, "two consumer creates of a watch of the verify requests", func() (int, bool) {
		n := takeCreates()
		asked = watches.count()
		return n, n >= 2
	})
	if err := relayed.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the relayed connection after the second consumer create: %v", err)
	}
	if requests.watcher.Following() {
		t.Fatalf("a listing found the watch of the verify requests following its bucket: a read completed, so no read stalled (consumer creates %+v)", seen)
	}
	for i, create := range seen {
		t.Logf("consumer create %d of a watch of the verify requests: %s from %d", i+1, create.DeliverPolicy, create.OptStartSeq)
	}
	for _, create := range seen[:2] {
		if create.DeliverPolicy != "last_per_subject" {
			t.Fatalf("a consumer create of a watch of the verify requests starts %s from %d: nats.go made the stalled read's consumer again, a walk from the stream's first sequence that the backoff does not hold back (creates %+v)", create.DeliverPolicy, create.OptStartSeq, seen)
		}
	}
	if asked < 2 {
		t.Fatalf("the second consumer create of a watch of the verify requests came when the watcher had asked its own handle for %d watches: a new watch made by no re-read, a listing's repair of a watcher it read as ended (creates %+v)", asked, seen)
	}
}

type requestWatchStop struct {
	entered chan struct{}
	release <-chan struct{}
	stopped chan struct{}
	once    sync.Once
	err     error
}

type heldRequestWatchStops struct {
	jetstream.KeyValue
	stops map[string]*requestWatchStop
}

func (k heldRequestWatchStops) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil || k.stops[keys] == nil {
		return watcher, err
	}
	return &heldRequestWatchStop{KeyWatcher: watcher, stop: k.stops[keys]}, nil
}

type heldRequestWatchStop struct {
	jetstream.KeyWatcher
	stop *requestWatchStop
}

func (w *heldRequestWatchStop) Stop() error {
	w.stop.once.Do(func() {
		close(w.stop.entered)
		if w.stop.release != nil {
			<-w.stop.release
		}
		w.stop.err = w.KeyWatcher.Stop()
		close(w.stop.stopped)
	})
	return w.stop.err
}
