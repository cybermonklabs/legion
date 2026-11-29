package cistore

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stalledScans is a bucket's jetstream handle whose every watch creates its consumer on the server,
// which then serves it, and delivers nothing to the watcher: the scan of a consumer that landed on
// a stalled server. It records when each watch was asked for.
type stalledScans struct {
	jetstream.KeyValue
	mu sync.Mutex
	at []time.Time
}

func (s *stalledScans) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	s.mu.Lock()
	s.at = append(s.at, time.Now())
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

// watches is when each watch was asked for, oldest first.
func (s *stalledScans) watches() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.at...)
}

// stalledWatcher is a watcher whose updates carry nothing of the real one's but its close.
type stalledWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w stalledWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// While every scan of the watch of the verify requests stalls, the watch reads the bucket again
// and again, each re-read a new watch that the server serves by walking the stream from its oldest
// verify message. Those re-reads back off: after each scan's idle timeout, the n-th re-read waits
// 5 s doubled n-1 times, so the gaps between the watches grow (15 s, 20 s, 30 s).
func TestARereadLoopOverStalledScansBacksOff(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openVerifyingStore(t, conn)
	base := dispatchWriter(t, conn).store.kv()
	stalled := &stalledScans{KeyValue: base.WatchHandle()}
	requests := NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if listed, err := requests.list(ctx, bus.NewKeyValue(base.Legacy(), stalled, base.Streams())); err == nil {
		t.Fatalf("a listing over a scan that delivers nothing answered %+v, want an error", listed)
	}

	at := testwait.Until(t, "four watches of the verify requests: the first and three re-reads", func() ([]time.Time, bool) {
		at := stalled.watches()
		return at, len(at) >= 4
	})
	for i := range 3 {
		gap, least := at[i+1].Sub(at[i]), kvwatch.ScanIdleTimeout+(5*time.Second)<<i
		t.Logf("re-read %d came %s after the watch before it", i+1, gap.Round(10*time.Millisecond))
		if gap < least {
			t.Errorf("re-read %d came %s after the watch before it, want at least %s: the scan's idle timeout and a wait of %s", i+1, gap.Round(10*time.Millisecond), least, least-kvwatch.ScanIdleTimeout)
		}
	}
	if t.Failed() {
		t.Logf("the watches came at %v", at)
	}
}

// A watcher that ended is made again by a listing on the writer's connection: the first attempt at
// once, each later one after the backoff (5 s, then 10 s, then 20 s), a listing between attempts
// refused with when the next is due. Once a listing has found the copy following again, the backoff
// starts again: the next end is made again at once, and the attempt after it 5 s later, not at the
// backoff's next wait.
func TestAListingMakesAnEndedWatchAgainAtOnceThenByTheBackoff(t *testing.T) {
	url := testnats.URL(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openVerifyingStore(t, conn)
	requests := NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	start := time.Unix(1_800_000_000, 0)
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
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := requests.list(ctx, kv)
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
	// The listing that makes the watcher again answers that the watch does not follow the bucket
	// until the new read completes, as the next pass's listing finds it; the clock stays put, so no
	// listing between makes another attempt.
	testwait.Until(t, "a listing once the watcher made again on a live connection follows the bucket", func() (error, bool) {
		err := listOn(secondKV)
		return err, err == nil
	})
	ended(second)
	expect(secondKV, 36*time.Second, attempted)
	expect(secondKV, 40*time.Second, heldBack)
	expect(secondKV, 41*time.Second, attempted)
}
