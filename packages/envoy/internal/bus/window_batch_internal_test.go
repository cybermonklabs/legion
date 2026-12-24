package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func internalBatchItems() []BatchItem {
	items := make([]BatchItem, 20)
	for i := range items {
		item := sizeEnvelope("notifications.dispatch.issue.T-1.message.created", "p")
		item.EventID = fmt.Sprintf("batch-%d", i)
		item.DedupeKey = item.EventID
		items[i] = BatchItem{Item: item}
	}
	return items
}

func TestAFastBatchToAServerBefore214SendsNothing(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.10.29", "2.13.9", "2.14.0", "2.15.4", ""} {
		t.Run(version, func(t *testing.T) {
			_, url := testnats.Start(t)
			var reads atomic.Int32
			var answer atomic.Bool
			client := batchClientReading(t, url, func(ctx context.Context, _ *nats.Conn) (string, error) {
				reads.Add(1)
				if version == "" && !answer.Load() {
					<-ctx.Done()
					return "", ctx.Err()
				}
				if version == "" {
					return "2.15.4", nil
				}
				return version, nil
			})
			items := internalBatchItems()
			w := client.WindowUntil(nil)
			outcome := testwait.Receive(t, "version-gated batch", w.PublishBatchAsync(t.Context(), items))
			if version == "2.14.0" || version == "2.15.4" {
				if outcome.Err != nil || outcome.Stored != 20 {
					t.Fatalf("supported version: %+v", outcome)
				}
			} else {
				var stopped *BatchStopError
				if !errors.As(outcome.Err, &stopped) || stopped.BatchesNotAllowed() != (version != "") || outcome.Sent != 0 {
					t.Fatalf("version %q: %+v, want unsent stop, batches not allowed %t", version, outcome, version != "")
				}
				info, err := client.JS().StreamInfo(Stream)
				if err != nil || info.State.Msgs != 0 {
					t.Fatalf("gate stored messages: %v, %v", info, err)
				}
			}
			answer.Store(true)
			next := testwait.Receive(t, "second version-gated batch", w.PublishBatchAsync(t.Context(), items))
			wantReads := int32(1)
			if version == "" {
				wantReads = 2
				if next.Err != nil || next.Stored != 20 {
					t.Fatalf("retry after unanswered version: %+v", next)
				}
			}
			if got := reads.Load(); got != wantReads {
				t.Fatalf("version reads = %d, want %d", got, wantReads)
			}
		})
	}
}

func TestAWindowAfterAReconnectHoldsItsSendsToTheNewMaxPayload(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{url}, WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	w := client.WindowUntil(nil).(*window)
	items := internalBatchItems()
	if err := testwait.Receive(t, "first window send", w.PublishAsync(items[0].Item)); err != nil {
		t.Fatal(err)
	}
	server.Restart(t, "max_payload: 16384\njetstream {}\n")
	testwait.Until(t, "new connection limit", func() (int64, bool) {
		limit := client.Conn.MaxPayload()
		return limit, client.Connected() && limit == 16384
	})
	if err := testwait.Receive(t, "old window send", w.PublishAsync(items[1].Item)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("old window = %v, want unavailable", err)
	}
	big := items[1].Item
	big.Payload = strings.Repeat("p", 20000)
	fresh := client.WindowUntil(nil).(*window)
	if err := testwait.Receive(t, "new window oversized send", fresh.PublishAsync(big)); !errors.Is(err, ErrTooLarge) || fresh.lifeEnded() != nil {
		t.Fatalf("new window = %v, pinned %t, want unpinned too large", err, fresh.lifeEnded() != nil)
	}
	third := client.WindowUntil(nil).(*window)
	items[5].Item.Payload = strings.Repeat("p", 20000)
	if refused := third.BatchRefusals(items); refused[0] != nil || !errors.Is(refused[5], ErrTooLarge) || third.lifeEnded() != nil {
		t.Fatalf("batch preflight under 16384 = %v, pinned %t, want only the 20000-byte item too large", refused, third.lifeEnded() != nil)
	}
	server.Restart(t, "max_payload: 65536\njetstream {}\n")
	testwait.Until(t, "the larger connection limit", func() (int64, bool) {
		limit := client.Conn.MaxPayload()
		return limit, client.Connected() && limit == 65536
	})
	if refused := third.BatchRefusals(items); refused[5] != nil || third.lifeEnded() != nil {
		t.Fatalf("batch preflight after the reconnect = %v, pinned %t, want the 20000-byte item within 65536", refused, third.lifeEnded() != nil)
	}
	if result := testwait.Receive(t, "batch after the reconnect", third.PublishBatchAsync(t.Context(), items)); result.Err != nil || result.Stored != 20 {
		t.Fatalf("batch after the reconnect = %+v, want 20 covered", result)
	}
	more := internalBatchItems()
	for i := range more {
		more[i].Item.EventID += "-more"
		more[i].Item.DedupeKey = more[i].Item.EventID
	}
	client.maxPayloadCap = 1
	defer func() { client.maxPayloadCap = 0 }()
	if result := testwait.Receive(t, "pinned-limit batch", third.PublishBatchAsync(t.Context(), more)); result.Err != nil || result.Stored != 20 {
		t.Fatalf("window reread the limit it read once pinned: %+v", result)
	}
}

func TestAFastBatchChecksItsSizesAgainstTheConnectionItPins(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{url}, WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	items := internalBatchItems()
	items[5].Item.Payload = strings.Repeat("p", 20000)
	w := client.WindowUntil(nil).(*window)
	if refused := w.BatchRefusals(items); refused[5] != nil {
		t.Fatalf("preflight under 65536 = %v, want the 20000-byte item within the limit", refused)
	}
	shrink := func() {
		server.Restart(t, "max_payload: 16384\njetstream {}\n")
		testwait.Until(t, "the smaller connection limit", func() (int64, bool) {
			limit := client.Conn.MaxPayload()
			return limit, client.Connected() && limit == 16384
		})
	}
	w.connectionWaitEntered.Store(&shrink)
	outcome := testwait.Receive(t, "batch pinned to the smaller limit", w.PublishBatchAsync(t.Context(), items))
	var stopped *BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || outcome.Sent != 0 || w.lifeEnded() == nil {
		t.Fatalf("batch = %+v, pinned %t, want a pinned, unsent stop for too large", outcome, w.lifeEnded() != nil)
	}
	info, err := client.JS().StreamInfo(Stream)
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("stream after the refused batch: %v, %v, want no message", info, err)
	}
}

func TestAFastBatchRefusesItsActualMessageIDBeforePinning(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithMaxPayloadCap(2048))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	items := internalBatchItems()
	items[4].MsgID = strings.Repeat("i", 2048)
	w := client.WindowUntil(nil).(*window)
	if refused := w.BatchRefusals(items); !errors.Is(refused[4], ErrTooLarge) || w.lifeEnded() != nil {
		t.Fatalf("actual-id preflight = %v, pinned %t", refused[4], w.lifeEnded() != nil)
	}
	outcome := testwait.Receive(t, "oversized actual-id batch", w.PublishBatchAsync(t.Context(), items))
	var stopped *BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || errors.Is(outcome.Err, ErrTooLarge) || errors.Is(outcome.Err, ErrRefused) || outcome.Sent != 0 || w.lifeEnded() != nil {
		t.Fatalf("actual-id batch = %+v, pinned %t", outcome, w.lifeEnded() != nil)
	}
}

func TestAFastBatchGateKeepsAnUnansweredStreamReadForItsWindow(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client, err := ConnectOwningStream([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	held := proxy.Withhold(jsAPI("STREAM.INFO", Stream), "")
	w := client.WindowUntil(nil)
	items := internalBatchItems()
	first := testwait.Receive(t, "unanswered stream gate", w.PublishBatchAsync(t.Context(), items))
	testwait.Receive(t, "stream read held", held.Held())
	var stopped *BatchStopError
	if !errors.As(first.Err, &stopped) || stopped.BatchesNotAllowed() || first.Sent != 0 {
		t.Fatalf("unanswered stream gate = %+v", first)
	}
	held.Release()
	again := testwait.Receive(t, "the same window's gate", w.PublishBatchAsync(t.Context(), items))
	if !errors.As(again.Err, &stopped) || stopped.BatchesNotAllowed() || again.Sent != 0 {
		t.Fatalf("the same window after its unanswered read = %+v, want its kept stop", again)
	}
	fresh := testwait.Receive(t, "a new window's gate", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items))
	if fresh.Err != nil || fresh.Stored != 20 {
		t.Fatalf("a new window = %+v, want covered batch", fresh)
	}
}

func pinnedThroughProxy(t *testing.T) (*window, *testnats.Proxy) {
	t.Helper()
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	proxy := testnats.StartProxy(t, url)
	client, err := Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	return w, proxy
}

func TestAWindowsRunsWaitOnOneUnansweredStreamRead(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	held := proxy.Withhold(jsAPI("STREAM.INFO", Stream), "")
	defer held.Release()
	const wait = 300 * time.Millisecond
	answers := make(chan error, 3)
	began := time.Now()
	for range 3 {
		go func() { answers <- w.batchGate(t.Context(), wait) }()
	}
	for range 3 {
		if err := testwait.Receive(t, "a run's gate", answers); err == nil || errors.Is(err, ErrStreamTakesNoBatch) {
			t.Fatalf("gate over an unanswered stream read = %v, want the read's failure", err)
		}
	}
	took := time.Since(began)
	if reads := held.Count(); reads != 1 {
		t.Errorf("three runs of one window sent %d stream reads, want one", reads)
	}
	if took >= 2*wait {
		t.Errorf("three runs over one unanswered stream read took %s, want about one wait of %s", took, wait)
	}
}

func TestAFastBatchGateReadsAgainAfterARunGaveUpItsRead(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	held := proxy.Withhold(jsAPI("STREAM.INFO", Stream), "")
	ctx, cancel := context.WithCancel(t.Context())
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- w.batchGate(ctx, publishAcknowledgementTimeout) }()
	testwait.Receive(t, "the stream read held", held.Held())
	cancel()
	if err := testwait.Receive(t, "the gate of the run that gave up", gaveUp); !errors.Is(err, context.Canceled) {
		t.Fatalf("gate whose run ended = %v, want its context's end", err)
	}
	held.Release()
	if err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
		t.Fatalf("gate after a run gave up its read = %v, want a fresh read of the stream", err)
	}
}

func TestAFastBatchCountsAMessageNatsGoRefusesAsUnsent(t *testing.T) {
	t.Parallel()
	for _, oversized := range []int{5, 19} {
		t.Run(fmt.Sprint("item ", oversized), func(t *testing.T) {
			_, url := testnats.StartConfig(t, "max_payload: 16384\njetstream {}\n", []string{"-js"}, true)
			client, err := ConnectOwningStream([]string{url})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			setStreamAllowsBatches(t, client.Conn, true)
			items := internalBatchItems()
			items[oversized].Item.Payload = strings.Repeat("p", 20000)
			w := client.WindowUntil(nil).(*window)
			w.payloadMax, w.payloadKnown = 1<<20, true
			outcome := testwait.Receive(t, "batch with a message nats.go refuses", w.PublishBatchAsync(t.Context(), items))
			var stopped *BatchStopError
			if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || outcome.Sent != oversized {
				t.Fatalf("outcome = %+v, want a stop for too large with Sent %d", outcome, oversized)
			}
		})
	}
}

func TestAFastBatchWhoseServerFallsSilentAnswersNotAcknowledgedAfterItsWait(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client, err := ConnectOwningStream([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	var firstAnswered atomic.Bool
	client.ObserveAcknowledgedSends(func(time.Duration) { firstAnswered.Store(true) })
	var silenced atomic.Pointer[testnats.Withheld]
	t.Cleanup(func() {
		if held := silenced.Load(); held != nil {
			held.Release()
		}
	})
	deadline := func() time.Time {
		if firstAnswered.Load() && silenced.Load() == nil {
			silenced.Store(proxy.Withhold("", ""))
		}
		return time.Now().Add(time.Minute)
	}
	began := time.Now()
	outcome := testwait.Receive(t, "batch past the first answer", client.WindowUntil(deadline).PublishBatchAsync(t.Context(), internalBatchItems()))
	took := time.Since(began)
	if !errors.Is(outcome.Err, ErrNotAcknowledged) || outcome.Sent != 20 {
		t.Fatalf("batch whose server fell silent = %+v, want not acknowledged with all 20 sent", outcome)
	}
	if took < publishAcknowledgementTimeout || took >= publishAcknowledgementTimeout+time.Second {
		t.Errorf("unanswered commit answered after %s, want about the wait of %s", took, publishAcknowledgementTimeout)
	}
}

func batchClientReading(t *testing.T, url string, read func(context.Context, *nats.Conn) (string, error), options ...ConnectOption) *Client {
	t.Helper()
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	client, err := Connect([]string{url}, append(options, WithConnectedVersion(read))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestAFastBatchReadsTheServerOncePerPinnedLife(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	var reads atomic.Int32
	client := batchClientReading(t, url, func(context.Context, *nats.Conn) (string, error) {
		reads.Add(1)
		return "2.15.4", nil
	}, WithReconnectWait(10*time.Millisecond))
	items := internalBatchItems()
	for range 2 {
		if result := testwait.Receive(t, "batch on same life", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items)); result.Err != nil {
			t.Fatal(result.Err)
		}
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("same life's version read %d times, want once", got)
	}
	old := client.WindowUntil(nil).(*window)
	if err := old.pinToSend(); err != nil {
		t.Fatal(err)
	}
	server.Restart(t, "jetstream {}\n")
	testwait.Until(t, "old pin ended", func() (bool, bool) { up := old.current(); return up, !up && client.Connected() })
	if result := testwait.Receive(t, "new life's batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items)); result.Err != nil {
		t.Fatal(result.Err)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("new life version reads = %d, want two total", got)
	}
}

func TestAFastBatchWhoseFirstSubscriptionIsRefusedSentNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClientReading(t, url, func(context.Context, *nats.Conn) (string, error) {
		return "2.15.4", nil
	})
	conn := client.Connection()
	reader := testnats.Connect(t, url)
	t.Cleanup(reader.Close)
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	const holdSubject = "wbatch.sent.hold"
	if _, err := conn.Subscribe(holdSubject, func(*nats.Msg) {
		close(entered)
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Publish(holdSubject, nil); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "a callback to hold subscription drain open", entered)

	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	if err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
		t.Fatal(err)
	}
	if err := conn.Drain(); err != nil {
		t.Fatal(err)
	}
	if conn.Status() != nats.DRAINING_SUBS || !w.current() {
		t.Fatal("the pending callback did not keep the pinned connection in subscription drain")
	}

	items := internalBatchItems()
	outcome := testwait.Receive(t, "the batch's refused acknowledgement subscription", w.PublishBatchAsync(t.Context(), items))
	t.Logf("refused first subscription: %+v", outcome)
	if !errors.Is(outcome.Err, ErrUnavailable) || !errors.Is(outcome.Err, nats.ErrConnectionDraining) {
		t.Fatalf("outcome = %+v, want the first subscription's connection-draining refusal", outcome)
	}
	if outcome.Sent != 0 || outcome.Stored != 0 {
		t.Errorf("outcome = %+v, want no messages handed off or covered", outcome)
	}
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stream messages after refused first subscription: %d", info.State.Msgs)
	if info.State.Msgs != 0 {
		t.Errorf("stream holds %d messages after a refused subscription, want none", info.State.Msgs)
	}

	control, err := Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(control.Close)
	covered := testwait.Receive(t, "the same items on a connection accepting subscriptions", control.WindowUntil(nil).PublishBatchAsync(t.Context(), items))
	t.Logf("fresh-connection control: %+v", covered)
	if covered.Err != nil || covered.Sent != len(items) || covered.Stored != len(items) {
		t.Fatalf("control batch = %+v, want all %d items covered", covered, len(items))
	}
}

func TestAFastBatchWhoseFirstAnswerFailsCountsItsHandOff(t *testing.T) {
	t.Parallel()
	for _, unanswered := range []bool{false, true} {
		t.Run(fmt.Sprintf("unanswered=%t", unanswered), func(t *testing.T) {
			_, url := testnats.Start(t)
			proxy := testnats.StartProxy(t, url)
			client, err := ConnectOwningStream([]string{proxy.URL()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			setStreamAllowsBatches(t, client.Conn, true)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			if err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
				t.Fatal(err)
			}
			items := internalBatchItems()
			want := ErrBatchStopped
			if unanswered {
				held := proxy.Withhold(items[0].Item.Topic, "")
				defer held.Release()
				want = ErrNotAcknowledged
			} else {
				setStreamAllowsBatches(t, client.Conn, false)
			}
			result := testwait.Receive(t, "the first hand-off's failed answer", w.PublishBatchAsync(t.Context(), items))
			if result.Sent != 1 || result.Stored != 0 || !errors.Is(result.Err, want) {
				t.Fatalf("outcome = %+v, want Sent=1 Stored=0 and %v", result, want)
			}
		})
	}
}
