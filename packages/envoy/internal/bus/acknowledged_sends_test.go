package bus_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

func TestTheDetailedObserverNamesEachSendAndTheOldOneLeavesRequestsOut(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	var mu sync.Mutex
	var sends []bus.AcknowledgedSend
	client.ObserveSends(func(send bus.AcknowledgedSend) {
		mu.Lock()
		defer mu.Unlock()
		if send.RoundTrip <= 0 {
			t.Errorf("observed %+v, want a round trip above 0", send)
		}
		send.RoundTrip = 0
		sends = append(sends, send)
	})
	items := batchItems(5)
	holder := contracts.LegacyAgentSubject("observed-holder")
	request := func(id string) {
		t.Helper()
		if err := testwait.Receive(t, "the stored request", client.WindowUntil(nil).Request(holder, numberedEnvelope(holder, 200),
			bus.RequestOptions{MsgID: bus.ForwardMsgID(id, holder)})); err != nil {
			t.Fatal(err)
		}
	}
	if err := testwait.Receive(t, "the single publish", client.WindowUntil(nil).PublishAsync(items[0])); err != nil {
		t.Fatal(err)
	}
	requireBatchCovered(t, testwait.Receive(t, "the batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), bus.AsPublished(items[1:])).Outcome), 4)
	request("first")
	if err := testwait.Receive(t, "the refused publish", client.WindowUntil(nil).PublishAsync(numberedEnvelope(uncapturedTopic, 100))); err == nil {
		t.Fatal("uncaptured send accepted")
	}
	if err := testwait.Receive(t, "the request nothing stores", client.WindowUntil(nil).Request(uncapturedTopic, numberedEnvelope(uncapturedTopic, 101),
		bus.RequestOptions{MsgID: bus.ForwardMsgID("unstored", uncapturedTopic), Timeout: 300 * time.Millisecond})); !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("a request nothing stores answered %v, want ErrNotAcknowledged", err)
	}
	want := []bus.AcknowledgedSend{
		{Subject: items[0].Topic}, {Subject: items[1].Topic}, {Subject: items[4].Topic}, {Subject: holder, Request: true},
	}
	mu.Lock()
	got := slices.Clone(sends)
	mu.Unlock()
	if !slices.Equal(got, want) {
		t.Fatalf("observed %+v, want %+v: a publish, a batch's first message and its commit, and a request, each once", got, want)
	}

	var durations int
	client.ObserveAcknowledgedSends(func(time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		durations++
	})
	request("second")
	if err := testwait.Receive(t, "the publish beside it", client.WindowUntil(nil).PublishAsync(numberedEnvelope(items[0].Topic, 300))); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if durations != 1 || len(sends) != len(want) {
		t.Fatalf("the duration observer took %d sends and the one it replaced holds %d, want 1, the publish alone, and %d", durations, len(sends), len(want))
	}
}
