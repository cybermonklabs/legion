package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock/clocktest"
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
			outcome := testwait.Receive(t, "version-gated batch", w.PublishBatchAsync(t.Context(), items).Outcome)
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
			next := testwait.Receive(t, "second version-gated batch", w.PublishBatchAsync(t.Context(), items).Outcome)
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
	if refused, whole := third.BatchRefusals(items); whole != nil || refused[0] != nil || !errors.Is(refused[5], ErrTooLarge) || third.lifeEnded() == nil {
		t.Fatalf("batch preflight under 16384 = %v (the window's %v), pinned %t, want only the 20000-byte item too large on the window's pinned connection", refused, whole, third.lifeEnded() != nil)
	}
	server.Restart(t, "max_payload: 65536\njetstream {}\n")
	testwait.Until(t, "the larger connection limit", func() (int64, bool) {
		limit := client.Conn.MaxPayload()
		return limit, client.Connected() && limit == 65536
	})
	if refused, whole := third.BatchRefusals(items); refused != nil || !errors.Is(whole, ErrUnavailable) {
		t.Fatalf("the preflight of a window whose connection the reconnect replaced = %v (the window's %v), want the window refused unavailable once, for every item", refused, whole)
	}
	fourth := client.WindowUntil(nil).(*window)
	if refused, whole := fourth.BatchRefusals(items); whole != nil || refused[5] != nil || fourth.lifeEnded() == nil {
		t.Fatalf("batch preflight after the reconnect = %v (the window's %v), pinned %t, want the 20000-byte item within 65536 on the window's pinned connection", refused, whole, fourth.lifeEnded() != nil)
	}
	if result := testwait.Receive(t, "batch after the reconnect", fourth.PublishBatchAsync(t.Context(), items).Outcome); result.Err != nil || result.Stored != 20 {
		t.Fatalf("batch after the reconnect = %+v, want 20 covered", result)
	}
	more := internalBatchItems()
	for i := range more {
		more[i].Item.EventID += "-more"
		more[i].Item.DedupeKey = more[i].Item.EventID
	}
	client.maxPayloadCap = 1
	defer func() { client.maxPayloadCap = 0 }()
	if result := testwait.Receive(t, "pinned-limit batch", fourth.PublishBatchAsync(t.Context(), more).Outcome); result.Err != nil || result.Stored != 20 {
		t.Fatalf("window reread the limit it read once pinned: %+v", result)
	}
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
	items := internalBatchItems()
	items[5].Item.Payload = strings.Repeat("p", 20000)
	big := items[5].Item
	sends := []struct {
		kind    string
		refused error
		send    func(w *window) error
	}{
		{"a single publish", ErrTooLarge, func(w *window) error {
			return testwait.Receive(t, "the single publish's answer", w.PublishAsync(big))
		}},
		{"a request", ErrTooLarge, func(w *window) error {
			return testwait.Receive(t, "the request's answer", w.Request(big.Topic, big, RequestOptions{MsgID: StoredMsgID(big)}))
		}},
		{"a batch's refusals", ErrTooLarge, func(w *window) error {
			refusals, whole := w.BatchRefusals(items)
			if whole != nil {
				return whole
			}
			return refusals[5]
		}},
		{"a batch", ErrBatchStopped, func(w *window) error {
			return testwait.Receive(t, "the batch's answer for the message", w.PublishBatchAsync(t.Context(), items).Answers[5])
		}},
	}
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	for _, row := range sends {
		if err := row.send(w); !errors.Is(err, row.refused) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("control: %s of a 20000-byte message on the pinned connection of max_payload 16384 = %v, want %v", row.kind, err, row.refused)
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
		if err := row.send(w); !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrBatchStopped) {
			t.Errorf("%s of a 20000-byte message once the window's connection of max_payload 16384 was lost = %v, want ErrUnsent wrapping %v", row.kind, err, ErrUnavailable)
		}
	}
	if limit := w.payloadLimit(); limit != 65536 {
		t.Errorf("the lost window's max payload = %d, want the new connection's 65536, not the one it read", limit)
	}
	if err := testwait.Receive(t, "a new window's send", client.WindowUntil(nil).PublishAsync(big)); err != nil {
		t.Fatalf("control: a new window's send of the 20000-byte message under max_payload 65536 = %v, want it stored", err)
	}
}

// A window's batch checks are held to the max payload of the connection it pins, though the client
// read a larger one before the pin: here a reconnect to a server of a smaller max_payload lands as
// the pin waits for its connection. Its refusals pin before they read the limit, and its batch checks
// its messages again once pinned.
func TestAFastBatchChecksItsSizesAgainstTheConnectionItPins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		check func(t *testing.T, client *Client, w *window, items []BatchItem)
	}{
		{"its refusals", func(t *testing.T, _ *Client, w *window, items []BatchItem) {
			if refused, whole := w.BatchRefusals(items); whole != nil || refused[0] != nil || !errors.Is(refused[5], ErrTooLarge) || w.lifeEnded() == nil {
				t.Fatalf("refusals whose pin met a reconnect to max_payload 16384 = %v (the window's %v), pinned %t, want the 20000-byte item too large on the pinned connection", refused, whole, w.lifeEnded() != nil)
			}
		}},
		{"its batch", func(t *testing.T, client *Client, w *window, items []BatchItem) {
			outcome := testwait.Receive(t, "batch pinned to the smaller limit", w.PublishBatchAsync(t.Context(), items).Outcome)
			var stopped *BatchStopError
			if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrTooLarge) || outcome.Sent != 0 || w.lifeEnded() == nil {
				t.Fatalf("batch = %+v, pinned %t, want a pinned, unsent stop for too large", outcome, w.lifeEnded() != nil)
			}
			info, err := client.JS().StreamInfo(Stream)
			if err != nil || info.State.Msgs != 0 {
				t.Fatalf("stream after the refused batch: %v, %v, want no message", info, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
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
			row.check(t, client, w, items)
		})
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
	if refused, whole := client.WindowUntil(nil).BatchRefusals(items); whole != nil || !errors.Is(refused[4], ErrTooLarge) {
		t.Fatalf("actual-id preflight = %v (the window's %v), want too large", refused, whole)
	}
	w := client.WindowUntil(nil).(*window)
	outcome := testwait.Receive(t, "oversized actual-id batch", w.PublishBatchAsync(t.Context(), items).Outcome)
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
	first := testwait.Receive(t, "unanswered stream gate", w.PublishBatchAsync(t.Context(), items).Outcome)
	testwait.Receive(t, "stream read held", held.Held())
	var stopped *BatchStopError
	if !errors.As(first.Err, &stopped) || stopped.BatchesNotAllowed() || first.Sent != 0 {
		t.Fatalf("unanswered stream gate = %+v", first)
	}
	held.Release()
	again := testwait.Receive(t, "the same window's gate", w.PublishBatchAsync(t.Context(), items).Outcome)
	if !errors.As(again.Err, &stopped) || stopped.BatchesNotAllowed() || again.Sent != 0 {
		t.Fatalf("the same window after its unanswered read = %+v, want its kept stop", again)
	}
	fresh := testwait.Receive(t, "a new window's gate", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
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
	w, proxy := pinnedThroughProxy(t)
	held := proxy.Withhold(jsAPI("STREAM.INFO", Stream), "")
	defer held.Release()
	const wait = 300 * time.Millisecond
	answers := make(chan error, 3)
	began := time.Now()
	for range 3 {
		go func() {
			_, err := w.batchGate(t.Context(), wait)
			answers <- err
		}()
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
	go func() {
		_, err := w.batchGate(ctx, publishAcknowledgementTimeout)
		gaveUp <- err
	}()
	testwait.Receive(t, "the stream read held", held.Held())
	cancel()
	if err := testwait.Receive(t, "the gate of the run that gave up", gaveUp); !errors.Is(err, context.Canceled) {
		t.Fatalf("gate whose run ended = %v, want its context's end", err)
	}
	held.Release()
	if _, err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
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
	refused := testwait.Receive(t, "the first window's batch", first.PublishBatchAsync(t.Context(), items).Outcome)
	var stopped *BatchStopError
	if !errors.As(refused.Err, &stopped) || !stopped.BatchesNotAllowed() || refused.Gate == 0 {
		t.Fatalf("the first window's batch on a stream refusing fast batches = %+v, want the gate's refusal under its read's order", refused)
	}
	setStreamAllowsBatches(t, client.Conn, true)
	allowed := testwait.Receive(t, "the second window's batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
	if allowed.Err != nil || allowed.Gate <= refused.Gate {
		t.Fatalf("the second window's batch once the stream allows fast batches = %+v, want covered under an order above the first read's %d", allowed, refused.Gate)
	}
	again := testwait.Receive(t, "the first window's later batch", first.PublishBatchAsync(t.Context(), items).Outcome)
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
			items[i].Item.EventID += suffix
			items[i].Item.DedupeKey = items[i].Item.EventID
		}
		return testwait.Receive(t, what, w.PublishBatchAsync(t.Context(), items).Outcome)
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
	sends := first.PublishBatchAsync(t.Context(), internalBatchItems()[:2])
	testwait.Receive(t, "the first window's observer of its commit to be called", observing)
	second := client.WindowUntil(nil).(*window)
	if err := second.pinToSend(); err != nil {
		t.Fatal(err)
	}
	read, err := second.batchGate(t.Context(), publishAcknowledgementTimeout)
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
	sends := first.PublishBatchAsync(t.Context(), internalBatchItems()[:3])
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
		items[i].Item.EventID += "-newer"
		items[i].Item.DedupeKey = items[i].Item.EventID
	}
	committed := testwait.Receive(t, "the newer window's committed batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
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
			items[oversized].Item.Payload = strings.Repeat("p", 20000)
			w := client.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			w.payloadMax, w.payloadKnown = 1<<20, true
			outcome := testwait.Receive(t, "batch with a message nats.go refuses", w.PublishBatchAsync(t.Context(), items).Outcome)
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
	outcome := testwait.Receive(t, "batch past the first answer", client.WindowUntil(deadline).PublishBatchAsync(t.Context(), internalBatchItems()).Outcome)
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
		if result := testwait.Receive(t, "batch on same life", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome); result.Err != nil {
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
	if result := testwait.Receive(t, "new life's batch", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome); result.Err != nil {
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
	if _, err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
		t.Fatal(err)
	}
	if err := conn.Drain(); err != nil {
		t.Fatal(err)
	}
	if conn.Status() != nats.DRAINING_SUBS || !w.current() {
		t.Fatal("the pending callback did not keep the pinned connection in subscription drain")
	}

	items := internalBatchItems()
	outcome := testwait.Receive(t, "the batch's refused acknowledgement subscription", w.PublishBatchAsync(t.Context(), items).Outcome)
	t.Logf("refused first subscription: %+v", outcome)
	if !errors.Is(outcome.Err, ErrUnavailable) || !errors.Is(outcome.Err, nats.ErrConnectionDraining) {
		t.Fatalf("outcome = %+v, want the first subscription's connection-draining refusal", outcome)
	}
	if outcome.Sent != 0 || outcome.Stored != 0 {
		t.Errorf("outcome = %+v, want no messages handed off or covered", outcome)
	}
	single := answeredAtOnce(t, "the first single publish on the draining connection", w.PublishAsync(items[0].Item))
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
	covered := testwait.Receive(t, "the same items on a connection accepting subscriptions", control.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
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
			sends := w.PublishBatchAsync(t.Context(), internalBatchItems()[:4])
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
			if _, err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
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
			result := testwait.Receive(t, "the first hand-off's failed answer", w.PublishBatchAsync(t.Context(), items).Outcome)
			if result.Sent != 1 || result.Stored != 0 || !errors.Is(result.Err, want) {
				t.Fatalf("outcome = %+v, want Sent=1 Stored=0 and %v", result, want)
			}
		})
	}
}

type cutBeforeFirstCommit struct {
	jetstreamext.FastPublisher
	cut         func() (restore func())
	commits     int
	first       error
	firstClosed bool
}

func (p *cutBeforeFirstCommit) CommitMsg(ctx context.Context, msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.commits++
	if p.commits > 1 {
		return p.FastPublisher.CommitMsg(ctx, msg, opts...)
	}
	restore := p.cut()
	defer restore()
	ack, err := p.FastPublisher.CommitMsg(ctx, msg, opts...)
	p.first, p.firstClosed = err, p.FastPublisher.IsClosed()
	return ack, err
}

func TestAFastBatchCutAgainBeforeItsCloseLeavesNoSubscription(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	setStreamAllowsBatches(t, owner.Conn, true)
	proxy := testnats.StartProxy(t, url)
	client, err := Connect([]string{proxy.URL()}, WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(w.conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Stream(testwait.Context(t), Stream); err != nil {
		t.Fatal(err)
	}
	publisher, err := jetstreamext.NewFastPublisher(js, jetstreamext.FastPublishFlowControl{AckTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	before := w.conn.NumSubscriptions()
	msg, err := batchMessage(internalBatchItems()[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.AddMsg(msg); err != nil {
		t.Fatal(err)
	}
	if open := w.conn.NumSubscriptions(); open != before+1 {
		t.Fatalf("control: the batch's first message left %d subscriptions, want its acknowledgement subscription beside %d", open, before)
	}
	reconnecting := w.conn.StatusChanged(nats.RECONNECTING)
	t.Cleanup(func() { w.conn.RemoveStatusListener(reconnecting) })
	cut := func() {
		proxy.Cut()
		<-reconnecting
	}
	cut()
	ending := &cutBeforeFirstCommit{FastPublisher: publisher, cut: func() func() {
		cut()
		return proxy.Restore
	}}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.closeOnNextLife(ending, w.lifeEnded())
	}()
	proxy.Restore()
	testwait.Receive(t, "the batch's end", ended)
	if !errors.Is(ending.first, nats.ErrReconnectBufExceeded) || ending.firstClosed {
		t.Fatalf("control: the ending cut again before its publish answered %v with the batch closed %t, want nats.go's refusal of the publish with the batch open", ending.first, ending.firstClosed)
	}
	if !publisher.IsClosed() || w.conn.NumSubscriptions() != before {
		t.Fatalf("after the second cut the batch is closed %t with %d subscriptions, want it closed with %d", publisher.IsClosed(), w.conn.NumSubscriptions(), before)
	}
}

type interruptedBatch struct {
	jetstreamext.FastPublisher
	interrupt func()
	atClose   bool
	added     int
	committed bool
}

func (p *interruptedBatch) publishFor(w *window) {
	w.newFastPublisher = func(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		fast, err := jetstreamext.NewFastPublisher(js, opts...)
		p.FastPublisher = fast
		return p, err
	}
}

func (p *interruptedBatch) AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	ack, err := p.FastPublisher.AddMsg(msg, opts...)
	p.added++
	if !p.atClose && p.added == 2 {
		p.interrupt()
	}
	return ack, err
}

func (p *interruptedBatch) CommitMsg(ctx context.Context, msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	if p.atClose && !p.committed {
		p.committed = true
		return nil, errors.New("ack timeout")
	}
	return p.FastPublisher.CommitMsg(ctx, msg, opts...)
}

func (p *interruptedBatch) Close(ctx context.Context) (*jetstreamext.BatchAck, error) {
	if p.atClose {
		p.interrupt()
	}
	return p.FastPublisher.Close(ctx)
}

func TestAStoppedWindowsFastBatchIsClosedOnItsLiveConnection(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
		t.Fatal(err)
	}
	items := internalBatchItems()[:3]
	topic := items[0].Item.Topic
	published := make(chan *nats.Msg, 16)
	if _, err := w.conn.ChanSubscribe(topic, published); err != nil {
		t.Fatal(err)
	}
	before := w.conn.NumSubscriptions()
	publisher := &interruptedBatch{interrupt: func() {
		w.answers.mu.Lock()
		defer w.answers.mu.Unlock()
		w.answers.stopped = true
	}}
	publisher.publishFor(w)
	outcome := testwait.Receive(t, "the batch whose window stopped", w.PublishBatchAsync(t.Context(), items).Outcome)
	if !errors.Is(outcome.Err, ErrWindowStopped) || outcome.Sent != 2 {
		t.Fatalf("the batch whose window stopped = %+v, want %v with Sent 2", outcome, ErrWindowStopped)
	}
	testwait.Until(t, "the stopped batch to be closed with its subscription", func() (int, bool) {
		open := w.conn.NumSubscriptions()
		return open, publisher.IsClosed() && open == before
	})
	const after = "published after the close"
	if err := w.conn.Publish(topic, []byte(after)); err != nil {
		t.Fatal(err)
	}
	var closes []string
	for {
		msg := testwait.Receive(t, "the publish after the close", published)
		if string(msg.Data) == after {
			break
		}
		if len(msg.Data) == 0 {
			closes = append(closes, msg.Reply)
		}
	}
	if len(closes) != 1 || !strings.HasSuffix(closes[0], ".3.3.$FI") || !w.current() {
		t.Fatalf("the stopped batch sent empty messages with replies %q, its connection still current %t, want orbit.go's close alone, third of the batch, on the live connection", closes, w.current())
	}
}

// The core subscription on the owner's subject sees every message published there, so it shows an
// empty one that the test's server, which knows fast batches, would not store.
func TestALostFastBatchIsEndedWithNoWriteOnItsSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		atClose  bool
		attempts int32
		want     error
		sent     int
	}{
		{"lost between two of its messages", false, 0, ErrUnavailable, 2},
		{"lost as its close begins", true, 0, ErrNotAcknowledged, 3},
		{"lost while NATS stays away through three attempts", false, 3, ErrUnavailable, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			owner, err := ConnectOwningStream([]string{url})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			setStreamAllowsBatches(t, owner.Conn, true)
			observer := testnats.Connect(t, url)
			published := make(chan *nats.Msg, 16)
			if _, err := observer.ChanSubscribe(replyPathEnvelope(1).Topic, published); err != nil {
				t.Fatal(err)
			}
			if err := observer.Flush(); err != nil {
				t.Fatal(err)
			}

			proxy := testnats.StartProxy(t, url)
			var older atomic.Bool
			var failed atomic.Int32
			rp, err := DialReplyPath([]string{proxy.URL()}, liveInbox, nil, WithName(t.Name()), WithConnectInBackground(), WithReconnectWait(10*time.Millisecond),
				WithReconnectErrClock(func() time.Time {
					failed.Add(1)
					return time.Now()
				}),
				WithConnectedVersion(func(context.Context, *nats.Conn) (string, error) {
					if older.Load() {
						return "2.10.29", nil
					}
					return "2.15.4", nil
				}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(rp.Close)
			requireConfirmed(t, rp, "once DialReplyPath returned")
			w := rp.WindowUntil(nil).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatal(err)
			}
			if _, err := w.batchGate(t.Context(), publishAcknowledgementTimeout); err != nil {
				t.Fatal(err)
			}
			conn, life, before := w.conn, w.lifeEnded(), w.conn.NumSubscriptions()
			publisher := &interruptedBatch{atClose: row.atClose, interrupt: func() {
				older.Store(true)
				proxy.Cut()
				<-life
			}}
			publisher.publishFor(w)
			outcome := testwait.Receive(t, "the batch whose connection was lost", w.PublishBatchAsync(t.Context(), internalBatchItems()[:3]).Outcome)
			if !errors.Is(outcome.Err, row.want) || outcome.Sent != row.sent {
				t.Fatalf("the batch %s = %+v, want %v with Sent %d", row.name, outcome, row.want, row.sent)
			}
			if publisher.IsClosed() || conn.NumSubscriptions() != before+1 {
				t.Fatalf("control: with NATS away the lost batch is closed %t with %d subscriptions, want it open with its own beside %d", publisher.IsClosed(), conn.NumSubscriptions(), before)
			}
			failed.Store(0)
			testwait.Until(t, "the client's failed attempts to reconnect", func() (int32, bool) {
				count := failed.Load()
				return count, count >= row.attempts
			})
			proxy.Restore()
			testwait.UntilChanged(t, "the fence to open on the next life", func() (ReplyPathStatus, bool, <-chan struct{}) {
				changed := rp.ConnectionChanged()
				return rp.Status(), rp.Connected(), changed
			})
			testwait.Until(t, "the lost batch to end with its subscription", func() (int, bool) {
				open := conn.NumSubscriptions()
				return open, publisher.IsClosed() && open == before
			})
			if rp.client.Connection() != conn {
				t.Fatal("the reply path's connection was replaced, want the one that was lost to reconnect")
			}
			var stopped *BatchStopError
			later := testwait.Receive(t, "a batch on the next life", rp.WindowUntil(nil).PublishBatchAsync(t.Context(), internalBatchItems()[:3]).Outcome)
			if !errors.As(later.Err, &stopped) || !errors.Is(stopped.Cause, ErrServerTakesNoBatch) || later.Sent != 0 {
				t.Fatalf("control: a batch on the next life = %+v, want it refused unsent as on a server before 2.14", later)
			}
			sendOnce(t, rp)
			for {
				msg := testwait.Receive(t, "the send on the next life to reach the owner's subject", published)
				if len(msg.Data) == 0 {
					t.Fatalf("an empty message was published on the owner's subject %s with reply %q", msg.Subject, msg.Reply)
				}
				if strings.Contains(string(msg.Data), replyPathEnvelope(1).EventID) {
					break
				}
			}
		})
	}
}

type refusedCommits struct {
	fastPublisher
	refusals []error
	commits  chan struct{}
	closed   bool
}

func (p *refusedCommits) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	p.commits <- struct{}{}
	if len(p.refusals) == 0 {
		p.closed = true
		return nil, context.Canceled
	}
	refusal := p.refusals[0]
	p.refusals = p.refusals[1:]
	return nil, refusal
}

func (p *refusedCommits) IsClosed() bool { return p.closed }

func TestALostFastBatchsRefusedEndIsPacedWithinOneLife(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	w := sharedServerClient(t, WithClock(fake)).WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatal(err)
	}
	refusals := []error{fmt.Errorf("batch commit failed: %w", nats.ErrConnectionDraining), errors.New("batch commit failed: broken pipe")}
	publisher := &refusedCommits{refusals: refusals, commits: make(chan struct{}, len(refusals)+1)}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.closeOnNextLife(publisher, endedLife)
	}()
	due := start
	for _, refusal := range refusals {
		testwait.Receive(t, fmt.Sprintf("the try that answers %v", refusal), publisher.commits)
		due = due.Add(reconnectRecheck)
		standJustBefore(t, fake, due, "the wait after a refused try")
		requireNothingYet(t, publisher.commits, "the next try")
		fake.Set(due)
	}
	testwait.Receive(t, "the try that ends the batch", publisher.commits)
	testwait.Receive(t, "the retries to stop once the batch is closed", ended)
	if !w.current() {
		t.Fatal("control: the window's connection was lost, so a later life could have brought the next try")
	}
}

type heldClose struct {
	stopHeldCommit
	closing chan struct{}
	ended   chan error
	closed  bool
}

func (p *heldClose) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	return nil, errors.New("ack timeout")
}

func (p *heldClose) Close(ctx context.Context) (*jetstreamext.BatchAck, error) {
	close(p.closing)
	<-ctx.Done()
	p.closed = true
	p.ended <- ctx.Err()
	return nil, ctx.Err()
}

func (p *heldClose) IsClosed() bool { return p.closed }

func TestAFastBatchsCloseEndsWithItsConnectionsLife(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	publisher := &heldClose{closing: make(chan struct{}), ended: make(chan error, 1)}
	w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return publisher, nil
	}
	w.PublishBatchAsync(t.Context(), internalBatchItems()[:2])
	testwait.Receive(t, "the close to wait for its answer", publisher.closing)
	loseConnection(t, w, proxy)
	if err := testwait.Receive(t, "the close to end", publisher.ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("a close whose connection was lost ended with %v, want it cancelled at the loss", err)
	}
}
