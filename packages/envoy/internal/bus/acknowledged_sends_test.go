package bus_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachAcknowledgedSendIsObservedOnceWithItsRoundTrip(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url, testnats.ProxyLatency(20*time.Millisecond))
	client := batchClient(t, proxy.URL())
	var mu sync.Mutex
	var observed []time.Duration
	client.ObserveSends(func(send bus.AcknowledgedSend) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, send.RoundTrip)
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

// deliberate gives item the deliberate class, which the bus asks of a Dispatch request to an agent's
// subject: it refuses an unclassified one ("controller delivery classification").
func deliberate(item contracts.Envelope) contracts.Envelope {
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	return item
}

func TestTheObserverNamesEachSendAndANewOneTakesItsPlace(t *testing.T) {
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
		if err := testwait.Receive(t, "the stored request", client.WindowUntil(nil).Request(holder, deliberate(numberedEnvelope(holder, 200)),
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

	var requests, publishes int
	client.ObserveSends(func(send bus.AcknowledgedSend) {
		mu.Lock()
		defer mu.Unlock()
		if send.Request {
			requests++
		} else {
			publishes++
		}
	})
	request("second")
	if err := testwait.Receive(t, "the publish beside it", client.WindowUntil(nil).PublishAsync(numberedEnvelope(items[0].Topic, 300))); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 1 || publishes != 1 || len(sends) != len(want) {
		t.Fatalf("the new observer took %d requests and %d publishes and the one it replaced holds %d sends, want 1, 1 and %d", requests, publishes, len(sends), len(want))
	}
}

func TestAnAcknowledgementIsTimedWhenTheBusReadsIt(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	window := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	client := batchClient(t, proxy.URL(), bus.WithWindowClock(window))
	client.ObserveSends(func(bus.AcknowledgedSend) { window.Advance(7 * time.Second) })
	w := client.WindowUntil(nil)
	items := batchItems(7)
	holder := contracts.LegacyAgentSubject("ses_acknowledged_at")
	for i, row := range []struct {
		name string
		send func() <-chan error
	}{
		{"a publish", func() <-chan error { return w.PublishAsync(items[0]) }},
		{"a stored publish", func() <-chan error {
			return w.PublishStoredAsync(items[1].Topic, items[1], bus.StoredMsgID(items[1]), nil)
		}},
		{"a request", func() <-chan error {
			return w.Request(holder, deliberate(items[2]), bus.RequestOptions{MsgID: bus.ForwardMsgID("acknowledged-at", holder), Timeout: time.Hour})
		}},
	} {
		held := proxy.WithholdPublishAck(bus.Stream, uint64(i+1))
		t.Cleanup(held.Release)
		answer := row.send()
		// A send the bus refuses answers before any acknowledgement is held: fail on that answer
		// at once, not at the give-up.
		testwait.UntilBeforeAnswer(t, "the acknowledgement of "+row.name+" to be held", row.name, answer, func() (struct{}, bool) {
			select {
			case <-held.Held():
				return struct{}{}, true
			default:
				return struct{}{}, false
			}
		})
		if got := w.AcknowledgedAt(answer); !got.IsZero() {
			t.Fatalf("%s with no answer yet has the time %v, want none", row.name, got)
		}
		window.Advance(3 * time.Second)
		read := window.Now()
		held.Release()
		testwait.Until(t, "the answer of "+row.name, func() (int, bool) { return len(answer), len(answer) == 1 })
		window.Advance(20 * time.Second)
		if err := <-answer; err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got := w.AcknowledgedAt(answer); !got.Equal(read) {
			t.Errorf("%s has the time %v, want %v, when the bus read its acknowledgement", row.name, got, read)
		}
	}

	batch := items[3:]
	last := len(batch) - 1
	held := proxy.WithholdPublishAck(bus.Stream, uint64(len(items)))
	t.Cleanup(held.Release)
	sends := w.PublishBatchAsync(t.Context(), bus.AsPublished(batch))
	testwait.Receive(t, "the answer to the batch's commit to be held", held.Held())
	if got := w.AcknowledgedAt(sends.Answers[last]); !got.IsZero() {
		t.Fatalf("the batch's last item has the time %v before the commit's answer, want none", got)
	}
	window.Advance(3 * time.Second)
	commit := window.Now()
	held.Release()
	requireBatchCovered(t, testwait.Receive(t, "the batch's outcome", sends.Outcome), len(batch))
	window.Advance(20 * time.Second)
	for i, answer := range sends.Answers {
		if err := <-answer; err != nil {
			t.Fatalf("item %d of the batch: %v", i, err)
		}
	}
	for i, answer := range sends.Answers[:last] {
		if got := w.AcknowledgedAt(answer); got.IsZero() || got.After(commit) {
			t.Errorf("item %d of the batch has the time %v, want one no later than %v, when the bus read the commit's answer", i, got, commit)
		}
	}
	if got := w.AcknowledgedAt(sends.Answers[last]); !got.Equal(commit) {
		t.Errorf("the batch's last item has the time %v, want %v, when the bus read the commit's answer", got, commit)
	}

	refused := w.PublishAsync(numberedEnvelope(uncapturedTopic, 100))
	if err := <-refused; err == nil {
		t.Fatal("the bus took a publish that the stream does not capture")
	}
	if got := w.AcknowledgedAt(refused); !got.IsZero() {
		t.Errorf("a refused publish has the time %v, want none", got)
	}
}
