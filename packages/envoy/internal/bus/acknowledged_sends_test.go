package bus_test

import (
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEachAcknowledgedSendIsObservedOnceWithItsRoundTrip(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url, testnats.ProxyLatency(20*time.Millisecond))
	client := batchClient(t, proxy.URL())
	var mu sync.Mutex
	var observed []time.Duration
	client.ObserveAcknowledgedSends(func(elapsed time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, elapsed)
	})
	items := batchItems(10)
	w := client.WindowUntil(nil)
	for _, item := range items[:3] {
		if err := testwait.Receive(t, "single send", w.PublishAsync(item)); err != nil {
			t.Fatal(err)
		}
	}
	requireBatchCovered(t, testwait.Receive(t, "observed batch", w.PublishBatchAsync(t.Context(), bus.AsPublished(items[3:7])).Outcome), 4)
	if err := testwait.Receive(t, "uncaptured send", w.PublishAsync(numberedEnvelope(uncapturedTopic, 100))); err == nil {
		t.Fatal("uncaptured send accepted")
	}
	bustest.SetStreamAllowsBatches(t, client.Conn, false)
	if outcome := testwait.Receive(t, "refused batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), bus.AsPublished(items[7:])).Outcome); outcome.Err == nil {
		t.Fatal("disabled batch accepted")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(observed) != 5 {
		t.Fatalf("observations = %v, want five", observed)
	}
	for _, elapsed := range observed {
		if elapsed < 20*time.Millisecond {
			t.Errorf("observed %s, want at least 20ms", elapsed)
		}
	}
}
