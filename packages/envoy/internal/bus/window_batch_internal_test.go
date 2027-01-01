package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func internalBatchItems() []contracts.Envelope { return internalBatchOf("T-1", "batch", 20) }

func internalBatchOf(issue, name string, count int) []contracts.Envelope {
	items := make([]contracts.Envelope, count)
	for i := range items {
		item := sizeEnvelope("notifications.dispatch.issue."+issue+".message.created", "p")
		item.EventID = fmt.Sprintf("%s-%d", name, i)
		item.DedupeKey = item.EventID
		items[i] = item
	}
	return items
}

func messageOf(client *Client, item contracts.Envelope) (*nats.Msg, error) {
	return client.messageOn(item.Topic, item, StoredMsgID(item), nil)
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
	if err := testwait.Receive(t, "first window send", w.PublishAsync(items[0])); err != nil {
		t.Fatal(err)
	}
	server.Restart(t, "max_payload: 16384\njetstream {}\n")
	testwait.Until(t, "new connection limit", func() (int64, bool) {
		limit := client.Conn.MaxPayload()
		return limit, client.Connected() && limit == 16384
	})
	if err := testwait.Receive(t, "old window send", w.PublishAsync(items[1])); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("old window = %v, want unavailable", err)
	}
	big := items[1]
	big.Payload = strings.Repeat("p", 20000)
	fresh := client.WindowUntil(nil).(*window)
	if err := testwait.Receive(t, "new window oversized send", fresh.PublishAsync(big)); !errors.Is(err, ErrTooLarge) || fresh.lifeEnded() != nil {
		t.Fatalf("new window = %v, pinned %t, want unpinned too large", err, fresh.lifeEnded() != nil)
	}
	third := client.WindowUntil(nil).(*window)
	items[5].Payload = strings.Repeat("p", 20000)
	if refused, whole := third.BatchRefusals(AsPublished(items)); whole != nil || refused[0] != nil || !errors.Is(refused[5], ErrTooLarge) || third.lifeEnded() == nil {
		t.Fatalf("batch preflight under 16384 = %v (the window's %v), pinned %t, want only the 20000-byte item too large on the window's pinned connection", refused, whole, third.lifeEnded() != nil)
	}
	server.Restart(t, "max_payload: 65536\njetstream {}\n")
	testwait.Until(t, "the larger connection limit", func() (int64, bool) {
		limit := client.Conn.MaxPayload()
		return limit, client.Connected() && limit == 65536
	})
	if refused, whole := third.BatchRefusals(AsPublished(items)); refused != nil || !errors.Is(whole, ErrUnavailable) {
		t.Fatalf("the preflight of a window whose connection the reconnect replaced = %v (the window's %v), want the window refused unavailable once, for every item", refused, whole)
	}
	fourth := client.WindowUntil(nil).(*window)
	if refused, whole := fourth.BatchRefusals(AsPublished(items)); whole != nil || refused[5] != nil || fourth.lifeEnded() == nil {
		t.Fatalf("batch preflight after the reconnect = %v (the window's %v), pinned %t, want the 20000-byte item within 65536 on the window's pinned connection", refused, whole, fourth.lifeEnded() != nil)
	}
	if result := testwait.Receive(t, "batch after the reconnect", fourth.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome); result.Err != nil || result.Stored != 20 {
		t.Fatalf("batch after the reconnect = %+v, want 20 covered", result)
	}
	more := internalBatchItems()
	for i := range more {
		more[i].EventID += "-more"
		more[i].DedupeKey = more[i].EventID
	}
	more[3].Topic = contracts.LegacyAgentSubject("ses_pinned")
	more[3].ControllerDelivery = contracts.ControllerDeliveryRoutine
	client.maxPayloadCap = 1
	defer func() { client.maxPayloadCap = 0 }()
	if result := testwait.Receive(t, "pinned-limit batch", fourth.PublishBatchAsync(t.Context(), AsPublished(more)).Outcome); result.Err != nil || result.Stored != 20 {
		t.Fatalf("window reread the limit it read once pinned: %+v", result)
	}
	copied := internalBatchItems()[0]
	copied.Topic = contracts.LegacyAgentSubject("ses_pinned")
	copied.ControllerDelivery = contracts.ControllerDeliveryRoutine
	if err := testwait.Receive(t, "a session's copy under the pinned limit", fourth.PublishAsync(copied)); err != nil {
		t.Fatalf("a session's copy was held to a limit reread once pinned: %v", err)
	}
	if err := testwait.Receive(t, "a request to a session under the pinned limit", fourth.Request(copied.Topic, copied, RequestOptions{MsgID: "pinned-request"})); err != nil {
		t.Fatalf("a request to a session was held to a limit reread once pinned: %v", err)
	}
}

type sizedSend struct {
	kind    string
	refused error
	start   func(t *testing.T, w *window) (answer func() error)
}

type sizedBatch struct {
	name  string
	items []contracts.Envelope
}

func batchesPast16384() []sizedBatch {
	long, copied := internalBatchItems(), internalBatchItems()
	long[5].Payload = strings.Repeat("p", 20000)
	copied[5].Topic, copied[5].Payload = contracts.LegacyAgentSubject("ses_sized"), strings.Repeat("p", 10000)
	copied[5].ControllerDelivery = contracts.ControllerDeliveryRoutine
	return []sizedBatch{{"a 20000-byte message", long}, {"a session's copy of 10000 bytes", copied}}
}

func sizedSends(batches []sizedBatch) []sizedSend {
	var sends []sizedSend
	for _, batch := range batches {
		items, big := batch.items, batch.items[5]
		sends = append(sends,
			sizedSend{"a single publish of " + batch.name, ErrTooLarge, func(t *testing.T, w *window) func() error {
				answer := w.PublishAsync(big)
				return func() error { return testwait.Receive(t, "the single publish's answer", answer) }
			}},
			sizedSend{"a request with " + batch.name, ErrTooLarge, func(t *testing.T, w *window) func() error {
				answer := w.Request(big.Topic, big, RequestOptions{MsgID: StoredMsgID(big)})
				return func() error { return testwait.Receive(t, "the request's answer", answer) }
			}},
			sizedSend{"the refusals of a batch with " + batch.name, ErrTooLarge, func(_ *testing.T, w *window) func() error {
				refusals, whole := w.BatchRefusals(AsPublished(items))
				return func() error {
					if whole != nil {
						return whole
					}
					return refusals[5]
				}
			}},
			sizedSend{"a batch with " + batch.name, ErrBatchStopped, func(t *testing.T, w *window) func() error {
				answer := w.PublishBatchAsync(t.Context(), AsPublished(items)).Answers[5]
				return func() error { return testwait.Receive(t, "the batch's answer for the message", answer) }
			}})
	}
	return sends
}

func TestAWindowWhoseConnectionWasLostHoldsNoMessageToItsOldMaxPayload(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, "max_payload: 16384\njetstream {}\n", []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{url}, WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	sends := sizedSends(batchesPast16384())
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	for _, row := range sends {
		if err := row.start(t, w)(); !errors.Is(err, row.refused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("control: %s on the pinned connection of max_payload 16384 = %v, want %v", row.kind, err, row.refused)
		}
	}
	if !w.payloadKnown || w.payloadMax != 16384 {
		t.Fatalf("control: the window keeps a max payload of %d (read %t), want the pinned connection's 16384", w.payloadMax, w.payloadKnown)
	}
	server.Restart(t, "max_payload: 65536\njetstream {}\n")
	testwait.Until(t, "the pinned life to end and the larger connection limit", func() (int64, bool) {
		limit := client.Conn.MaxPayload()
		return limit, client.Connected() && limit == 65536 && !w.current()
	})
	for _, row := range sends {
		if err := row.start(t, w)(); !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrBatchStopped) {
			t.Errorf("%s once the window's connection of max_payload 16384 was lost = %v, want ErrUnsent wrapping %v", row.kind, err, ErrUnavailable)
		}
	}
	if limit := w.payloadLimit(); limit != 65536 {
		t.Errorf("the lost window's max payload = %d, want the new connection's 65536, not the one it read", limit)
	}
	for _, batch := range batchesPast16384() {
		if err := testwait.Receive(t, "a new window's send", client.WindowUntil(nil).PublishAsync(batch.items[5])); err != nil {
			t.Fatalf("control: a new window's send of %s under max_payload 65536 = %v, want it stored", batch.name, err)
		}
	}
}

func TestASendRefusedForSizeOnceItsConnectionEndedAnswersTheLoss(t *testing.T) {
	t.Parallel()
	for _, row := range sizedSends(batchesPast16384()[:1]) {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
			client, err := ConnectOwningStream([]string{url}, WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			setStreamAllowsBatches(t, client.Conn, true)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			w.payloadMu.Lock()
			letGo := sync.OnceFunc(w.payloadMu.Unlock)
			defer letGo()
			ids, started := make(chan uint64, 1), make(chan func() error, 1)
			go func() {
				ids <- goroutinetest.ID()
				started <- row.start(t, w)
			}()
			id := testwait.Receive(t, "the sender's goroutine", ids)
			testwait.Until(t, "the send to stand at its read of the max payload, its connection still current", func() (string, bool) {
				trace, _ := goroutinetest.Trace(id)
				return trace, strings.Contains(trace, "[sync.Mutex.Lock") && strings.Contains(trace, "(*window).payloadLimit(")
			})
			server.Restart(t, "max_payload: 16384\njetstream {}\n")
			testwait.Until(t, "the pinned life to end and the smaller connection limit", func() (int64, bool) {
				limit := client.Conn.MaxPayload()
				return limit, client.Connected() && limit == 16384 && !w.current()
			})
			letGo()
			err = testwait.Receive(t, "the send to return", started)()
			if !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrBatchStopped) {
				t.Fatalf("%s whose connection of max_payload 65536 ended as its size was checked, under the next one's 16384 = %v, want ErrUnsent wrapping %v", row.kind, err, ErrUnavailable)
			}
		})
	}
}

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

func requireEmptyStream(t *testing.T, client *Client) {
	t.Helper()
	if info, err := client.JS().StreamInfo(Stream); err != nil || info.State.Msgs != 0 {
		t.Fatalf("the stream after the refusal: %v, %v, want no message", info, err)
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
	sizeEnvelopeJSON(t, &items[4], 2048-MessageBytes(&nats.Msg{Header: windowHeader()}))
	if refused, whole := client.WindowUntil(nil).BatchRefusals(AsPublished(items)); whole != nil || !errors.Is(refused[4], ErrTooLarge) {
		t.Fatalf("actual-id preflight = %v (the window's %v), want too large", refused, whole)
	}
	w := client.WindowUntil(nil).(*window)
	outcome := testwait.Receive(t, "oversized actual-id batch", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	var stopped *BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || errors.Is(outcome.Err, ErrTooLarge) || errors.Is(outcome.Err, ErrRefused) || outcome.Sent != 0 || w.lifeEnded() != nil {
		t.Fatalf("actual-id batch = %+v, pinned %t", outcome, w.lifeEnded() != nil)
	}
}

func TestAKeyedFastBatchIsMeasuredUnderTheMessageIDItStores(t *testing.T) {
	t.Parallel()
	const limit = 4096
	client := fenceClient(t, WithMaxPayloadCap(limit), WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	items := internalBatchItems()[:2]
	items[1].DedupeKey = strings.Repeat("k", 1000)
	header := nats.Header{nats.ExpectedStreamHdr: {Stream}, nats.MsgIdHdr: {storageIDPrefix + strings.Repeat("a", 64)}}
	sizeEnvelopeJSON(t, &items[1], limit-MessageBytes(&nats.Msg{Header: header}))
	w := client.WindowUntil(nil)
	if refused, whole := w.BatchRefusals(AsPublished(items)); whole != nil || refused[0] != nil || refused[1] != nil {
		t.Fatalf("the refusals of a batch at the limit under its stored ids = %v (the window's %v), want none", refused, whole)
	}
	if outcome := testwait.Receive(t, "the batch at the limit", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome); outcome.Err != nil || outcome.Stored != 2 {
		t.Fatalf("the batch at the limit under its stored ids = %+v, want both stored", outcome)
	}
	stored, err := client.NextStoredMessage(testwait.Context(t), items[1].Topic, 2)
	if err != nil || !KeyedMessageID(stored.MsgID) {
		t.Fatalf("the batch stored its second item under %q, %v, want a keyed storage id", stored.MsgID, err)
	}
	items[1].Payload += "p"
	if refused, whole := w.BatchRefusals(AsPublished(items)); whole != nil || refused[0] != nil || !errors.Is(refused[1], ErrTooLarge) {
		t.Fatalf("the refusals one byte past the limit = %v (the window's %v), want the second item alone too large", refused, whole)
	}
	outcome := testwait.Receive(t, "the batch past the limit", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	var stopped *BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || outcome.Sent != 0 {
		t.Fatalf("the batch one byte past the limit = %+v, want an unsent stop for too large", outcome)
	}
}

func TestAFastBatchTakesAKeptCopyWithoutCoordinatesOnlyWithoutAKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		keyed   bool
		refused error
		stored  uint64
	}{
		{"clear", false, nil, 2},
		{"keyed", true, ErrInvalidKeptIdentity, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := lookupOf(nil)
			if row.keyed {
				env = messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
			}
			client := fenceClient(t, WithEnvironment(env))
			items := internalBatchItems()[:2]
			items[1].Topic = KeptRoleSubject("batched-keep")
			w := client.WindowUntil(nil)
			if refused, whole := w.BatchRefusals(AsPublished(items)); whole != nil || refused[0] != nil || !errors.Is(refused[1], row.refused) {
				t.Fatalf("the refusals of a batch with a kept copy = %v (the window's %v), want %v for the kept copy alone", refused, whole, row.refused)
			}
			outcome := testwait.Receive(t, "the batch with a kept copy", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			var stopped *BatchStopError
			if row.refused == nil {
				if outcome.Err != nil {
					t.Fatalf("the clear batch with a kept copy = %+v, want it stored", outcome)
				}
			} else if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, row.refused) || outcome.Sent != 0 {
				t.Fatalf("the keyed batch with a kept copy = %+v, want an unsent stop for %v", outcome, row.refused)
			}
			if held := storedMessages(t, client); held != row.stored {
				t.Fatalf("the stream holds %d messages, want %d", held, row.stored)
			}
		})
	}
}

func TestEveryWindowSendRefusesAHeaderBlockJetStreamCannotStore(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	items := internalBatchItems()
	items[5].DedupeKey = strings.Repeat("k", 65_535)
	for _, row := range sizedSends([]sizedBatch{{"a message", items}}) {
		if err := row.start(t, client.WindowUntil(nil).(*window))(); !errors.Is(err, row.refused) {
			t.Errorf("%s under a message id of over 65,535 bytes = %v, want %v", row.kind, err, row.refused)
		}
	}
	if held := storedMessages(t, client); held != 0 {
		t.Errorf("the stream holds %d messages of the refused sends, want none", held)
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
	first := testwait.Receive(t, "unanswered stream gate", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	testwait.Receive(t, "stream read held", held.Held())
	var stopped *BatchStopError
	if !errors.As(first.Err, &stopped) || stopped.BatchesNotAllowed() || first.Sent != 0 {
		t.Fatalf("unanswered stream gate = %+v", first)
	}
	held.Release()
	again := testwait.Receive(t, "the same window's gate", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	if !errors.As(again.Err, &stopped) || stopped.BatchesNotAllowed() || again.Sent != 0 {
		t.Fatalf("the same window after its unanswered read = %+v, want its kept stop", again)
	}
	fresh := testwait.Receive(t, "a new window's gate", client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	if fresh.Err != nil || fresh.Stored != 20 {
		t.Fatalf("a new window = %+v, want covered batch", fresh)
	}
}

func pinnedThroughProxy(t *testing.T, options ...ConnectOption) (*window, *testnats.Proxy) {
	t.Helper()
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	proxy := testnats.StartProxy(t, url)
	client, err := Connect([]string{proxy.URL()}, options...)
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

func loseConnection(t *testing.T, w *window, proxy *testnats.Proxy) {
	t.Helper()
	proxy.Cut()
	testwait.Until(t, "the window's connection to be lost", func() (bool, bool) {
		up := w.current()
		return up, !up
	})
}

func TestAWindowsRunsWaitOnOneUnansweredStreamRead(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	w, proxy := pinnedThroughProxy(t, WithPublishAcknowledgementClock(acknowledgements))
	held := proxy.Withhold(jsAPI("STREAM.INFO", Stream), "")
	defer held.Release()
	answers := make(chan error, 3)
	for range 3 {
		go func() {
			_, err := w.batchGate(t.Context())
			answers <- err
		}()
	}
	testwait.Receive(t, "the stream read held", held.Held())
	ended := []error{endsOnlyAt(t, acknowledgements, acknowledgements.Now().Add(publishAcknowledgementTimeout), "the runs' wait for the stream read", answers)}
	for range 2 {
		ended = append(ended, testwait.Receive(t, "a run's gate", answers))
	}
	for _, err := range ended {
		if err == nil || errors.Is(err, ErrStreamTakesNoBatch) {
			t.Fatalf("gate over an unanswered stream read = %v, want the read's failure", err)
		}
	}
	if reads := held.Count(); reads != 1 {
		t.Errorf("three runs of one window sent %d stream reads, want one", reads)
	}
}

func TestAFastBatchGateReadsAgainAfterARunGaveUpItsRead(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	held := proxy.Withhold(jsAPI("STREAM.INFO", Stream), "")
	ctx, cancel := context.WithCancel(t.Context())
	gaveUp := make(chan error, 1)
	go func() {
		_, err := w.batchGate(ctx)
		gaveUp <- err
	}()
	testwait.Receive(t, "the stream read held", held.Held())
	cancel()
	if err := testwait.Receive(t, "the gate of the run that gave up", gaveUp); !errors.Is(err, context.Canceled) {
		t.Fatalf("gate whose run ended = %v, want its context's end", err)
	}
	held.Release()
	if _, err := w.batchGate(t.Context()); err != nil {
		t.Fatalf("gate after a run gave up its read = %v, want a fresh read of the stream", err)
	}
}

// TestAFastBatchCarriesTheOrderOfTheGateReadThatDecidedIt runs batches on two windows of one
// client. The first window reads the stream refusing fast batches; the second, once the stream
// allows them, reads it allowing them, under a later order. A later batch of the first window is
// refused by its window's kept read, under that read's order, below the second's.
func TestAFastBatchCarriesTheOrderOfTheGateReadThatDecidedIt(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	setStreamAllowsBatches(t, client.Conn, false)
	items := internalBatchItems()
	first := client.WindowUntil(nil)
	refused := testwait.Receive(t, "the first window's batch", first.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	var stopped *BatchStopError
	if !errors.As(refused.Err, &stopped) || !stopped.BatchesNotAllowed() || refused.Gate == 0 {
		t.Fatalf("the first window's batch on a stream refusing fast batches = %+v, want the gate's refusal under its read's order", refused)
	}
	setStreamAllowsBatches(t, client.Conn, true)
	allowed := testwait.Receive(t, "the second window's batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	if allowed.Err != nil || allowed.Gate <= refused.Gate {
		t.Fatalf("the second window's batch once the stream allows fast batches = %+v, want covered under an order above the first read's %d", allowed, refused.Gate)
	}
	again := testwait.Receive(t, "the first window's later batch", first.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	if !errors.As(again.Err, &stopped) || !stopped.BatchesNotAllowed() || again.Gate != refused.Gate {
		t.Fatalf("the first window's later batch = %+v, want its kept refusal under its read's order %d", again, refused.Gate)
	}
}

// TestAFastBatchCarriesAnOrderOfItsOwnForTheServersAnswer runs three batches on one window. The
// first reads the stream allowing fast batches, which the window keeps, and is committed. Once the
// stream takes none, the second goes on the kept read and the server refuses it (10205): fresh
// evidence, under an order above the first's. Once the stream takes them again, the third goes on
// the same kept read and is committed: fresh evidence again, under an order above the second's.
// A read the window kept as refused is never followed by a batch that goes in that window, as
// TestAFastBatchCarriesTheOrderOfTheGateReadThatDecidedIt shows.
func TestAFastBatchCarriesAnOrderOfItsOwnForTheServersAnswer(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	w := client.WindowUntil(nil)
	batch := func(what, suffix string) BatchOutcome {
		items := internalBatchItems()
		for i := range items {
			items[i].EventID += suffix
			items[i].DedupeKey = items[i].EventID
		}
		return testwait.Receive(t, what, w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	}
	first := batch("the window's first batch", "-first")
	if first.Err != nil || first.Stored != 20 || first.Gate == 0 {
		t.Fatalf("the window's first batch on a stream allowing fast batches = %+v, want it covered under an order", first)
	}
	setStreamAllowsBatches(t, client.Conn, false)
	refused := batch("the batch the server refuses", "-refused")
	var stopped *BatchStopError
	if !errors.As(refused.Err, &stopped) || !stopped.BatchesNotAllowed() || refused.Sent != 1 || refused.Gate <= first.Gate {
		t.Fatalf("the window's batch on its kept read once the stream takes no fast batch = %+v, want the server's refusal of its first message under an order above the first batch's %d", refused, first.Gate)
	}
	setStreamAllowsBatches(t, client.Conn, true)
	again := batch("the batch once the stream takes fast batches again", "-again")
	if again.Err != nil || again.Stored != 20 || again.Gate <= refused.Gate {
		t.Fatalf("the window's batch on its kept read once the stream takes fast batches again = %+v, want it covered under an order above the refusal's %d", again, refused.Gate)
	}
}

// TestAFastBatchTakesItsCommitsOrderAsItReadsTheCommit commits a batch on one window whose
// observer of acknowledged sends, called once the batch read the commit's answer, waits while a
// second window of the same client reads the stream. The committed batch's order is below that
// read's: the batch took it as it read the commit's answer, before it called the observer.
func TestAFastBatchTakesItsCommitsOrderAsItReadsTheCommit(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	first := client.WindowUntil(nil).(*window)
	publisher := &markOnFirstAdd{mark: func() {}}
	first.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return publisher, nil
	}
	observing, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	client.ObserveAcknowledgedSends(func(time.Duration) {
		if publisher.committed {
			close(observing)
			<-release
		}
	})
	sends := first.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:2]))
	testwait.Receive(t, "the first window's observer of its commit to be called", observing)
	second := client.WindowUntil(nil).(*window)
	if err := second.pinToSend(); err != nil {
		t.Fatal(err)
	}
	read, err := second.batchGate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	letGo()
	committed := testwait.Receive(t, "the first window's committed batch", sends.Outcome)
	if committed.Err != nil || committed.Stored != 2 || committed.Gate == 0 || committed.Gate >= read {
		t.Fatalf("the batch whose observer waited while another window read the stream = %+v, want it committed under an order below that read's %d", committed, read)
	}
}

type heldBatchRefusal struct {
	jetstreamext.FastPublisher
	added   int
	adds    chan<- error
	next    <-chan struct{}
	release <-chan struct{}
}

func (p *heldBatchRefusal) AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	ack, err := p.FastPublisher.AddMsg(msg, opts...)
	p.added++
	p.adds <- err
	if err != nil {
		return ack, err
	}
	switch p.added {
	case 1:
		select {
		case <-p.next:
		case <-p.release:
		}
	case 2:
		<-p.release
	}
	return ack, err
}

func TestAFastBatchTakesItsRefusalsOrderAsTheRefusalArrives(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	first := client.WindowUntil(nil).(*window)
	added := make(chan error, 2)
	next, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	publisher := &heldBatchRefusal{adds: added, next: next, release: release}
	first.newFastPublisher = func(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		fast, err := jetstreamext.NewFastPublisher(js, opts...)
		if err != nil {
			return nil, err
		}
		publisher.FastPublisher = fast
		return publisher, nil
	}
	sends := first.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:3]))
	waitForAdd := func(what string) {
		t.Helper()
		if err := testwait.UntilBeforeAnswer(t, what, "the older batch", sends.Outcome, func() (error, bool) {
			select {
			case err := <-added:
				return err, true
			default:
				return nil, false
			}
		}); err != nil {
			t.Fatalf("%s = %v, want a successful hand-off", what, err)
		}
	}
	waitForAdd("the first batch's first add")
	setStreamAllowsBatches(t, client.Conn, false)
	close(next)
	waitForAdd("the first batch's second add")
	testwait.UntilBeforeAnswer(t, "the asynchronous refusal to close the batch", "the older batch", sends.Outcome, func() (bool, bool) {
		closed := publisher.IsClosed()
		return closed, closed
	})
	setStreamAllowsBatches(t, client.Conn, true)
	items := internalBatchItems()[:3]
	for i := range items {
		items[i].EventID += "-newer"
		items[i].DedupeKey = items[i].EventID
	}
	committed := testwait.Receive(t, "the newer window's committed batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
	if committed.Err != nil || committed.Stored != len(items) || committed.Gate == 0 {
		t.Fatalf("the newer window's batch = %+v, want all %d stored under its commit's order", committed, len(items))
	}
	letGo()
	stale := testwait.Receive(t, "the older window's delayed refusal", sends.Outcome)
	var stopped *BatchStopError
	if !errors.As(stale.Err, &stopped) || !stopped.BatchesNotAllowed() || stale.Sent != 2 || stale.Stored != 0 {
		t.Fatalf("the older window's batch = %+v, want its asynchronous refusal after two hand-offs and no covering answer", stale)
	}
	if stale.Gate == 0 || stale.Gate >= committed.Gate {
		t.Fatalf("the delayed refusal's order = %d, want nonzero and below the newer commit's %d", stale.Gate, committed.Gate)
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
			items[oversized].Payload = strings.Repeat("p", 20000)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			w.payloadMax, w.payloadKnown = 1<<20, true
			outcome := testwait.Receive(t, "batch with a message nats.go refuses", w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			var stopped *BatchStopError
			if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || outcome.Sent != oversized {
				t.Fatalf("outcome = %+v, want a stop for too large with Sent %d", outcome, oversized)
			}
		})
	}
}

// A batch waits for the answers to its first message and to its commit, and for none between them.
// The proxy holds the first batch's commit, so that batch stays open, and holds every answer of the
// server from the second batch's first one on: the stream still stores the whole second batch, which
// a batch that waited for further flow acknowledgements would leave cut short, and the second batch
// is covered while the first is open.
func TestAFastBatchBesideAnotherOpenOneDoesNotStall(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithPublishAcknowledgementClock(clocktest.New(time.Now())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	const count = 300
	publish := func(items []contracts.Envelope) <-chan BatchOutcome {
		return client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items)).Outcome
	}
	requireCovered := func(what string, outcome <-chan BatchOutcome) {
		t.Helper()
		if got := testwait.Receive(t, what, outcome); got.Err != nil || got.Sent != count || got.Stored != count {
			t.Fatalf("%s = %+v, want Sent and Stored %d with no error", what, got, count)
		}
	}
	items, other := internalBatchOf("T-1", "first", count), internalBatchOf("T-2", "second", count)
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	before := client.Conn.NumSubscriptions()
	var answered atomic.Int32
	client.ObserveAcknowledgedSends(func(time.Duration) {
		if answered.Add(1) == 2 {
			proxy.FreezeServerReplies()
		}
	})
	held := proxy.Withhold(items[count-1].Topic, strconv.Quote(items[count-1].EventID))
	defer held.Release()
	first := publish(items)
	testwait.Receive(t, "first commit held open", held.Held())
	second := publish(other)
	testwait.UntilBeforeAnswer(t, "the stream to store the whole second batch, every answer after its first held", "the second batch", second, func() (uint64, bool) {
		info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: other[0].Topic})
		if err != nil {
			t.Fatal(err)
		}
		stored := info.State.Subjects[other[0].Topic]
		return stored, stored == count
	})
	proxy.Restore()
	requireCovered("second batch", second)
	select {
	case outcome := <-first:
		t.Fatalf("control: the first batch ended %+v before its commit was released, want it open beside the second", outcome)
	default:
	}
	held.Release()
	requireCovered("first batch", first)
	if after := client.Conn.NumSubscriptions(); after != before {
		t.Fatalf("subscriptions = %d, want original %d", after, before)
	}
}

func TestAFastBatchWhoseServerFallsSilentAnswersNotAcknowledgedAfterItsWait(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	acknowledgements := clocktest.New(time.Now())
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithPublishAcknowledgementClock(acknowledgements))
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
	sends := client.WindowUntil(deadline).PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()))
	testwait.Until(t, "the first answer, and the server silent after it", func() (bool, bool) {
		silent := silenced.Load() != nil
		return silent, silent
	})
	outcome := endsOnlyAt(t, acknowledgements, acknowledgements.Now().Add(publishAcknowledgementTimeout), "the commit's wait for its answer", sends.Outcome)
	if !errors.Is(outcome.Err, ErrNotAcknowledged) || outcome.Sent != 20 {
		t.Fatalf("batch whose server fell silent = %+v, want not acknowledged with all 20 sent", outcome)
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

// TestACommitRefusedBeforeItsPublishIsNotHandedOff runs a batch of four whose commit answers as
// orbit.go v0.4.0's can once a refusal closed its publisher and dropped its subscription: nats.go's
// own ErrConnectionClosed, unwrapped, from subscribing again before the commit's publish, or, the
// control, a ping's failure wrapping it once the commit was published. Each message's
// acknowledgement covers the ones before it. A commit refused before its publish was not handed
// off: Sent counts the three messages before it, and its item answers ErrUnsent wrapping the
// lost connection. The control's commit counts in Sent, and its item answers the lost connection
// without ErrUnsent.
func TestACommitRefusedBeforeItsPublishIsNotHandedOff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		commit error
		sent   int
		unsent bool
	}{
		{"nats.go's refusal to subscribe before the commit's publish", nats.ErrConnectionClosed, 3, true},
		{"control: a ping's failure once the commit was published", fmt.Errorf("ping failed: %w", nats.ErrConnectionClosed), 4, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := fenceClient(t).WindowUntil(nil).(*window)
			w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
				return &failedCommit{commit: row.commit}, nil
			}
			sends := w.PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:4]))
			outcome := testwait.Receive(t, "the batch whose commit failed", sends.Outcome)
			if outcome.Sent != row.sent || outcome.Stored != 2 || !errors.Is(outcome.Err, ErrUnavailable) {
				t.Fatalf("the batch whose commit answered %v = %+v, want Sent %d, Stored 2 and %v", row.commit, outcome, row.sent, ErrUnavailable)
			}
			if err := answeredAtOnce(t, "the commit's item", sends.Answers[3]); errors.Is(err, ErrUnsent) != row.unsent || !errors.Is(err, ErrUnavailable) {
				t.Fatalf("the item of the commit that answered %v = %v, want %v with ErrUnsent %t", row.commit, err, ErrUnavailable, row.unsent)
			}
		})
	}
}

func TestAFastBatchWhoseFirstAnswerFailsCountsItsHandOff(t *testing.T) {
	t.Parallel()
	for _, unanswered := range []bool{false, true} {
		t.Run(fmt.Sprintf("unanswered=%t", unanswered), func(t *testing.T) {
			_, url := testnats.Start(t)
			proxy := testnats.StartProxy(t, url)
			acknowledgements := clocktest.New(time.Now())
			client, err := ConnectOwningStream([]string{proxy.URL()}, WithPublishAcknowledgementClock(acknowledgements))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			setStreamAllowsBatches(t, client.Conn, true)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			if _, err := w.batchGate(t.Context()); err != nil {
				t.Fatal(err)
			}
			items := internalBatchItems()
			want := ErrBatchStopped
			ended := func(outcome <-chan BatchOutcome) BatchOutcome {
				return testwait.Receive(t, "the first hand-off's refusal", outcome)
			}
			if unanswered {
				held := proxy.Withhold(items[0].Topic, "")
				defer held.Release()
				want = ErrNotAcknowledged
				ended = func(outcome <-chan BatchOutcome) BatchOutcome {
					testwait.Receive(t, "the first hand-off withheld", held.Held())
					return endsOnlyAt(t, acknowledgements, acknowledgements.Now().Add(publishAcknowledgementTimeout), "the first hand-off's wait", outcome)
				}
			} else {
				setStreamAllowsBatches(t, client.Conn, false)
			}
			result := ended(w.PublishBatchAsync(t.Context(), AsPublished(items)).Outcome)
			if result.Sent != 1 || result.Stored != 0 || !errors.Is(result.Err, want) {
				t.Fatalf("outcome = %+v, want Sent=1 Stored=0 and %v", result, want)
			}
		})
	}
}
