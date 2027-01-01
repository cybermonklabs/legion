//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWindowChecksItsSizesAgainstTheConnectionItPins(t *testing.T) {
	t.Parallel()
	long, copied := batchesPast16384()[:1], batchesPast16384()[1:]
	alone := func(send func(w *window, big contracts.Envelope) <-chan error) func(*testing.T, *Client, *window, []contracts.Envelope) {
		return func(t *testing.T, client *Client, w *window, items []contracts.Envelope) {
			if err := testwait.Receive(t, "the send pinned to the smaller limit", send(w, items[5])); !errors.Is(err, ErrTooLarge) || w.lifeEnded() == nil {
				t.Fatalf("a send whose pin met a reconnect to max_payload 16384 = %v, pinned %t, want it too large on the pinned connection", err, w.lifeEnded() != nil)
			}
			requireEmptyStream(t, client)
		}
	}
	for _, row := range []struct {
		name    string
		batches []sizedBatch
		check   func(t *testing.T, client *Client, w *window, items []contracts.Envelope)
	}{
		{"its single publish", copied, alone(func(w *window, big contracts.Envelope) <-chan error { return w.PublishAsync(big) })},
		{"its request", copied, alone(func(w *window, big contracts.Envelope) <-chan error {
			return w.Request(big.Topic, big, RequestOptions{MsgID: StoredMsgID(big)})
		})},
		{"its refusals", long, func(t *testing.T, _ *Client, w *window, items []contracts.Envelope) {
			if refused, whole := w.BatchRefusals(AsPublished(items)); whole != nil || refused[0] != nil || !errors.Is(refused[5], ErrTooLarge) || w.lifeEnded() == nil {
				t.Fatalf("refusals whose pin met a reconnect to max_payload 16384 = %v (the window's %v), pinned %t, want the sixth item too large on the pinned connection", refused, whole, w.lifeEnded() != nil)
			}
		}},
		{"its batch", batchesPast16384(), func(t *testing.T, client *Client, w *window, items []contracts.Envelope) {
			outcome := testwait.Receive(t, "batch pinned to the smaller limit", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			var stopped *BatchStopError
			if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || outcome.Sent != 0 || w.lifeEnded() == nil {
				t.Fatalf("batch = %+v, pinned %t, want a pinned, unsent stop for too large", outcome, w.lifeEnded() != nil)
			}
			requireEmptyStream(t, client)
		}},
	} {
		for _, batch := range row.batches {
			t.Run(row.name+", "+batch.name, func(t *testing.T) {
				t.Parallel()
				server, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
				client, err := ConnectOwningStream([]string{url}, WithReconnectWait(10*time.Millisecond))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(client.Close)
				setStreamAllowsBatches(t, client.Conn, true)
				if limit := client.payloadLimit(); limit != 65536 {
					t.Fatalf("control: the client reads a max payload of %d before the pin, want 65536", limit)
				}
				w := client.WindowUntil(nil).(*window)
				shrink := func() {
					server.Restart(t, "max_payload: 16384\njetstream {}\n")
					testwait.Until(t, "the smaller connection limit", func() (int64, bool) {
						limit := client.Conn.MaxPayload()
						return limit, client.Connected() && limit == 16384
					})
				}
				w.connectionWaitEntered.Store(&shrink)
				row.check(t, client, w, batch.items)
			})
		}
	}
}

func TestAFastBatchToAServerBefore214SendsNothing(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.10.29", "2.13.9", "2.14.0-RC.1", "2.14.0", "2.15.4", ""} {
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
			outcome := testwait.Receive(t, "version-gated batch", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			if version == "2.14.0" || version == "2.15.4" {
				if outcome.Err != nil || outcome.Stored != 20 || outcome.Gate == 0 {
					t.Fatalf("supported version: %+v, want covered under the order of the stream read", outcome)
				}
			} else {
				var stopped *BatchStopError
				if !errors.As(outcome.Err, &stopped) || stopped.BatchesNotAllowed() != (version != "") || outcome.Sent != 0 {
					t.Fatalf("version %q: %+v, want unsent stop, batches not allowed %t", version, outcome, version != "")
				}
				if refused := version != ""; refused != (outcome.Gate != 0) {
					t.Fatalf("version %q: %+v, want the order of the version read %t", version, outcome, refused)
				}
				info, err := client.JS().StreamInfo(Stream)
				if err != nil || info.State.Msgs != 0 {
					t.Fatalf("gate stored messages: %v, %v", info, err)
				}
			}
			answer.Store(true)
			next := testwait.Receive(t, "second version-gated batch", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			wantReads := int32(1)
			if version == "" {
				wantReads = 2
				if next.Err != nil || next.Stored != 20 || next.Gate == 0 {
					t.Fatalf("retry after unanswered version: %+v, want covered under the order of the stream read", next)
				}
			}
			if got := reads.Load(); got != wantReads {
				t.Fatalf("version reads = %d, want %d", got, wantReads)
			}
		})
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
		if result := testwait.Receive(t, "batch on same life", client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome); result.Err != nil {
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
	if result := testwait.Receive(t, "new life's batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome); result.Err != nil {
		t.Fatal(result.Err)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("new life version reads = %d, want two total", got)
	}
}

// TestASendWhoseSubscriptionIsRefusedSendsNothing holds a connection in subscription drain, where
// nats.go refuses a new subscription, and sends on a window pinned to it a fast batch, whose first
// message needs its acknowledgement subscription, and then a single publish, the client's first,
// which needs its reply subscription. Neither goes to NATS: the batch hands off nothing, the single
// publish answers ErrUnsent as its call returns, and the stream holds nothing. The same items go
// on a connection that takes subscriptions.
func TestASendWhoseSubscriptionIsRefusedSendsNothing(t *testing.T) {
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
	if _, err := w.batchGate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := conn.Drain(); err != nil {
		t.Fatal(err)
	}
	if conn.Status() != nats.DRAINING_SUBS || !w.current() {
		t.Fatal("the pending callback did not keep the pinned connection in subscription drain")
	}

	items := internalBatchItems()
	outcome := testwait.Receive(t, "the batch's refused acknowledgement subscription", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	t.Logf("refused first subscription: %+v", outcome)
	if !errors.Is(outcome.Err, ErrUnavailable) || !errors.Is(outcome.Err, nats.ErrConnectionDraining) {
		t.Fatalf("outcome = %+v, want the first subscription's connection-draining refusal", outcome)
	}
	if outcome.Sent != 0 || outcome.Stored != 0 {
		t.Errorf("outcome = %+v, want no messages handed off or covered", outcome)
	}
	single := answeredAtOnce(t, "the first single publish on the draining connection", w.PublishAsync(items[0]))
	if !errors.Is(single, ErrUnsent) {
		t.Fatalf("the first single publish on a connection in subscription drain answered %v, want ErrUnsent", single)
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
	covered := testwait.Receive(t, "the same items on a connection accepting subscriptions", control.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	t.Logf("fresh-connection control: %+v", covered)
	if covered.Err != nil || covered.Sent != len(items) || covered.Stored != len(items) {
		t.Fatalf("control batch = %+v, want all %d items covered", covered, len(items))
	}
}
