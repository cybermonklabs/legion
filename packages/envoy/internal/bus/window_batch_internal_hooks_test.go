//go:build testhooks

package bus

import (
	"errors"
	"testing"
	"time"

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
