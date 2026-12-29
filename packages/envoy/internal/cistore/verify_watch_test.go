package cistore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

type fakeWaits struct {
	mu      sync.Mutex
	idles   []fakeWait
	rereads []fakeWait
}

type fakeWait struct {
	d    time.Duration
	fire func()
}

func (f *fakeWaits) options() []kvwatch.Option {
	return []kvwatch.Option{kvwatch.WithAfterFunc(f.after), kvwatch.WithScanIdleAfterFunc(f.idleAfter)}
}

func (f *fakeWaits) after(d time.Duration, fire func()) kvwatch.Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rereads = append(f.rereads, fakeWait{d: d, fire: fire})
	return fakeTimer{}
}

func (f *fakeWaits) idleAfter(d time.Duration, fire func()) kvwatch.Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idles = append(f.idles, fakeWait{d: d, fire: fire})
	return fakeTimer{}
}

func (f *fakeWaits) idle(t *testing.T, n int) fakeWait {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("read %d's scan idle wait", n), func() (int, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.idles), len(f.idles) >= n
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idles[n-1]
}

func (f *fakeWaits) reread(t *testing.T, n int) fakeWait {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("re-read %d's wait", n), func() (int, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.rereads), len(f.rereads) >= n
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rereads[n-1]
}

type fakeTimer struct{}

func (fakeTimer) Stop() bool { return true }

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type listAnswer struct {
	listed []contracts.CIVerifyRequest
	err    error
}

func listWhileStalled(t *testing.T, requests *VerifyWatch, kv bus.KeyValue, waits *fakeWaits) fakeWait {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan listAnswer, 1)
	go func() {
		listed, err := requests.list(ctx, kv)
		done <- listAnswer{listed: listed, err: err}
	}()
	idle := waits.idle(t, 1)
	cancel()
	got := testwait.Receive(t, "the listing over the stalled scan to return", done)
	if got.err == nil {
		t.Fatalf("a listing over a scan that delivers nothing answered %+v, want an error", got.listed)
	}
	return idle
}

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

// If this test fails because it is brittle, delete it.
func TestAListingMakesAnEndedWatchAgainAtOnceThenByTheBackoff(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	st := writeVerifyRequest(t, s, strings.Repeat("b", 40))
	requests := newVerifyWatch(t)
	start := verifyRequestStored(t, s.kv(), st)
	now := start
	requests.now = func() time.Time { return now }
	on := func() (*natsgo.Conn, bus.KeyValue) {
		c := testnats.Connect(t, url)
		t.Cleanup(c.Close)
		return c, dispatchWriter(t, c).store.kv()
	}
	listOn := func(kv bus.KeyValue) error {
		_, err := requests.list(testwait.Context(t), kv)
		return err
	}
	ended := func(c *natsgo.Conn) {
		t.Helper()
		c.Close()
		testwait.Until(t, "the watcher on the closed connection to end", func() (error, bool) {
			err := requests.watcher.Err()
			return err, err != nil
		})
	}
	const (
		attempted = "making it again failed"
		heldBack  = "it is made again from"
	)
	expect := func(kv bus.KeyValue, offset time.Duration, want string) {
		t.Helper()
		now = start.Add(offset)
		if err := listOn(kv); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the listing %s after the first attempt answered %v, want an error saying %q", offset, err, want)
		}
	}

	first, firstKV := on()
	if err := listOn(firstKV); err != nil {
		t.Fatalf("the first listing: %v", err)
	}
	ended(first)
	expect(firstKV, 0, attempted)
	expect(firstKV, 4*time.Second, heldBack)
	expect(firstKV, 5*time.Second, attempted)
	expect(firstKV, 14*time.Second, heldBack)
	expect(firstKV, 15*time.Second, attempted)
	expect(firstKV, 34*time.Second, heldBack)

	second, secondKV := on()
	now = start.Add(35 * time.Second)
	listed, err := requests.list(testwait.Context(t), secondKV)
	if err != nil {
		t.Fatalf("the listing that made the watcher again on a live connection answered %v; want it to wait for the read it began and list the request", err)
	}
	if len(listed) != 1 || listed[0].Head.SHA != st.SHA {
		t.Fatalf("the listing that made the watcher again on a live connection answered %+v, want the one request the bucket holds", listed)
	}
	ended(second)
	expect(secondKV, 36*time.Second, attempted)
	expect(secondKV, 40*time.Second, heldBack)
	expect(secondKV, 41*time.Second, attempted)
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
