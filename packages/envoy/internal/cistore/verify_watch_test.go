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

// stalledScans is a bucket's jetstream handle whose every watch, of one key pattern (Watch) or of
// several (WatchFiltered, which bus.KeyValue.WatchKeysAndBarrier calls for the verify keys and the
// read barrier's key), creates its consumer on the server, which then serves it, and passes the
// watcher nothing of what it delivers but its close: a scan that stalls on the client's side
// alone. nats.go still hears the consumer's records and idle heartbeats, so it makes no consumer
// of its own; a server that sends nothing is TestAStalledVerifyReadMakesNoConsumerUntilItsReread's.
// It counts the watches asked for.
type stalledScans struct {
	jetstream.KeyValue
	mu      sync.Mutex
	watched int
}

func (s *stalledScans) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return s.stall(func() (jetstream.KeyWatcher, error) { return s.KeyValue.Watch(ctx, keys, opts...) })
}

func (s *stalledScans) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return s.stall(func() (jetstream.KeyWatcher, error) { return s.KeyValue.WatchFiltered(ctx, keys, opts...) })
}

// stall counts a watch asked for, makes it with watch, and answers a watcher whose updates carry
// nothing of what that watch delivers but its close.
func (s *stalledScans) stall(watch func() (jetstream.KeyWatcher, error)) (jetstream.KeyWatcher, error) {
	s.mu.Lock()
	s.watched++
	s.mu.Unlock()
	watcher, err := watch()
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

// watches is how many watches were asked for.
func (s *stalledScans) watches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watched
}

// stalledWatcher is a watcher whose updates carry nothing of the real one's but its close.
type stalledWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w stalledWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// fakeWaits stands in for time.AfterFunc in a VerifyWatch's watcher: it keeps every wait the
// watcher arms, and the test fires each one itself. A read's scan idle wait comes through its own
// hook (idleAfter, kvwatch.WithScanIdleAfterFunc) and every other wait through after
// (kvwatch.WithAfterFunc), so the two are told apart by what armed them, never by their duration,
// which they can share: verifyRereads.Wait(1) and kvwatch.ScanIdleTimeout are both 10 s. With the
// stream probe off (kvwatch.WithStreamProbeInterval), the other waits are the re-reads'.
type fakeWaits struct {
	mu      sync.Mutex
	idles   []fakeWait
	rereads []fakeWait
}

// fakeWait is one wait the watcher armed: how long it asked for, and what runs when it fires.
type fakeWait struct {
	d    time.Duration
	fire func()
}

// options are the watcher options that hand the watcher's waits to f.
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

// idle is the scan idle wait of the n-th read, counting from 1, once the watcher has armed it.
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

// reread is the n-th re-read's wait, counting from 1, once the watcher has armed it.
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

// fakeTimer is the Timer a fakeWaits hands back. Its Stop does nothing: a wait fires only when the
// test fires it.
type fakeTimer struct{}

func (fakeTimer) Stop() bool { return true }

// fakeClock is the clock a VerifyWatch's watcher measures a scan's idle time on (kvwatch.WithNow),
// which moves only when the test moves it.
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

// listAnswer is the return of one VerifyWatch.list call run on a goroutine of its own.
type listAnswer struct {
	listed []contracts.CIVerifyRequest
	err    error
}

// listWhileStalled lists requests through kv while its first scan stalls, cancelling the listing
// once waits has armed that scan's idle wait, and fails t if the listing answered without an error.
// It returns that idle wait so the caller can advance the clock and fire it.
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

// While every scan of the watch of the verify requests stalls, the watch reads the bucket again
// and again, each re-read a new watch that the server serves by walking the stream from its oldest
// verify message. Those re-reads back off: after each scan's idle timeout, the n-th re-read waits
// verifyRereads.Wait(n-1), the watch's own backoff wired into its watcher. The watcher's waits are
// the test's to fire and its clock the test's to move, so the test sits out none of them. The
// clock moves by each idle wait as the watcher armed it, so every scan times out whatever its idle
// timeout, and only the re-reads' waits are checked.
func TestARereadLoopOverStalledScansBacksOff(t *testing.T) {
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

// A watcher that ended is made again by a listing on the writer's connection: the first attempt at
// once, each later one after the backoff (5 s, then 10 s, then 20 s), a listing between attempts
// refused with when the next is due. The listing that makes it again on a live connection waits,
// within its bound, for the read it began, and lists the request once that read follows the bucket,
// rather than answering at once with an error. Once a listing has found the copy following again,
// the backoff starts again: the next end is made again at once, and the attempt after it 5 s later,
// not at the backoff's next wait.
func TestAListingMakesAnEndedWatchAgainAtOnceThenByTheBackoff(t *testing.T) {
	url := testnats.URL(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	st := writeVerifyRequest(t, s, strings.Repeat("b", 40))
	requests := newVerifyWatch(t)
	// The listing's clock starts at the moment the bucket stored the request, so the request is
	// younger than its MaxAge throughout, and no listing forgets it.
	start := verifyRequestStored(t, s.kv(), st)
	now := start
	requests.now = func() time.Time { return now }
	// on is a writer's handle on a connection of its own, which the test closes to end the watcher
	// that reads through it.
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
