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
	if refused := third.BatchRefusals(items); refused[0] != nil || third.lifeEnded() != nil {
		t.Fatalf("batch preflight = %v, pinned %t", refused, third.lifeEnded() != nil)
	}
	client.maxPayloadCap = 1
	defer func() { client.maxPayloadCap = 0 }()
	if result := testwait.Receive(t, "cached-limit batch", third.PublishBatchAsync(t.Context(), items)); result.Err != nil || result.Stored != 20 {
		t.Fatalf("window reread its limit: %+v", result)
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

func TestAFastBatchGateRetriesAnUnansweredStreamRead(t *testing.T) {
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
	second := testwait.Receive(t, "retried stream gate", w.PublishBatchAsync(t.Context(), items))
	if second.Err != nil || second.Stored != 20 {
		t.Fatalf("retry = %+v, want covered batch", second)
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
