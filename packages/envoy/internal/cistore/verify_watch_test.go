package cistore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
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
// 5 s doubled n-1 times, so the gaps between the watches grow (15 s, 20 s, 30 s), where a fixed
// 5 s wait made one every 15 s for as long as the stall lasted.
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
