package bus_test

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type batchWait struct{ wait time.Duration }

func (c batchWait) WithTimeout(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.wait)
}

func batchClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bustest.SetStreamAllowsBatches(t, client.Conn, true)
	return client
}

func batchItems(count int) []contracts.Envelope {
	items := make([]contracts.Envelope, count)
	for i := range items {
		item := numberedEnvelope(orderedStreamTopic, i)
		if i%2 != 0 {
			item.Topic = "notifications.dispatch.issue.T-1.comment.created"
		}
		item.Payload = fmt.Sprintf("batch-marker-%03d", i)
		items[i] = item
	}
	return items
}

func requireBatchCovered(t *testing.T, outcome bus.BatchOutcome, count int) {
	t.Helper()
	if outcome.Err != nil || outcome.Sent != count || outcome.Stored != count {
		t.Fatalf("batch outcome = %+v, want Sent and Stored %d with no error", outcome, count)
	}
}

func requireBatchPrefix(t *testing.T, client *bus.Client, items []contracts.Envelope, count int) {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != uint64(count) {
		t.Fatalf("stream holds %d messages, want %d", info.State.Msgs, count)
	}
	for i := range count {
		msg, err := client.JS().GetMsg(bus.Stream, info.State.FirstSeq+uint64(i))
		if err != nil {
			t.Fatal(err)
		}
		if got := sourceEventID(t, msg.Data); got != items[i].SourceEventID || msg.Subject != items[i].Topic {
			t.Fatalf("message %d is %s on %s, want %s on %s", i, got, msg.Subject, items[i].SourceEventID, items[i].Topic)
		}
		if got, want := msg.Header.Get(nats.MsgIdHdr), bus.StoredMsgID(items[i]); got != want {
			t.Fatalf("message %d id = %q, want %q", i, got, want)
		}
	}
}

func TestAFastBatchStoresItsEnvelopesInOrderWithOneCommit(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	items := batchItems(40)
	requireBatchCovered(t, testwait.Receive(t, "batch commit", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome), 40)
	requireBatchPrefix(t, client, items, 40)
}

func TestAFastBatchThatLosesAMessageStoresNothingPastIt(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client := batchClient(t, proxy.URL())
	items := batchItems(20)
	held := proxy.Withhold(items[4].Topic, items[4].Payload)
	defer held.Release()
	outcome := testwait.Receive(t, "lost batch outcome", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
	t.Logf("lost fifth outcome: %+v", outcome)
	testwait.Receive(t, "fifth message withheld", held.Held())
	if (!errors.Is(outcome.Err, bus.ErrBatchStopped) && !errors.Is(outcome.Err, bus.ErrNotAcknowledged)) || outcome.Stored > 4 {
		t.Fatalf("lost batch = %+v, want a stopped or unanswered prefix of at most 4", outcome)
	}
	requireBatchPrefix(t, client, items, 4)
}

func TestAFastBatchTheStreamRefusesMidwayStopsWithItsStoredPrefix(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	items := batchItems(20)
	items[4].Payload = strings.Repeat("p", 4096)
	bustest.SetStreamMaxMsgSize(t, client.Conn, 2048)
	outcome := testwait.Receive(t, "refused batch outcome", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
	if !errors.Is(outcome.Err, bus.ErrBatchStopped) || outcome.Stored > 4 {
		t.Fatalf("refused batch = %+v, want a stopped prefix of at most 4", outcome)
	}
	requireBatchPrefix(t, client, items, 4)
}

func TestAFastBatchWhoseFirstEnvelopeTheStreamHoldsGoesOn(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	items := batchItems(20)
	w := client.WindowUntil(nil)
	if err := testwait.Receive(t, "first envelope", w.PublishAsync(items[0])); err != nil {
		t.Fatal(err)
	}
	requireBatchCovered(t, testwait.Receive(t, "duplicate first batch", w.PublishBatchAsync(t.Context(), items).Outcome), 20)
	requireBatchPrefix(t, client, items, 20)
}

func TestAFastBatchOnAStreamThatAllowsNoBatchesSendsNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	items := batchItems(20)
	bustest.SetStreamAllowsBatches(t, client.Conn, false)
	w := client.WindowUntil(nil)
	outcome := testwait.Receive(t, "gate refusal", w.PublishBatchAsync(t.Context(), items).Outcome)
	var stopped *bus.BatchStopError
	if !errors.As(outcome.Err, &stopped) || !stopped.BatchesNotAllowed() || outcome.Sent != 0 {
		t.Fatalf("disabled stream outcome = %+v, want unsent BatchesNotAllowed", outcome)
	}
	requireBatchPrefix(t, client, items, 0)
	bustest.SetStreamAllowsBatches(t, client.Conn, true)
	still := testwait.Receive(t, "same window gate", w.PublishBatchAsync(t.Context(), items).Outcome)
	if !errors.Is(still.Err, bus.ErrBatchStopped) || still.Sent != 0 {
		t.Fatalf("same window forgot its gate: %+v", still)
	}
	requireBatchCovered(t, testwait.Receive(t, "new window gate", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome), 20)
}

// stopAfterThird's deadline passes, or its cancel runs, at the third read after the first message's
// answer: the batch reads the deadline once before each hand-off, so no message past the third goes.
func stopAfterThird(t *testing.T, client *bus.Client, cancel context.CancelFunc) func() time.Time {
	t.Helper()
	var firstAnswered atomic.Bool
	client.ObserveAcknowledgedSends(func(time.Duration) { firstAnswered.Store(true) })
	var checked atomic.Int32
	return func() time.Time {
		if firstAnswered.Load() && checked.Add(1) >= 3 {
			if cancel != nil {
				cancel()
			} else {
				return time.Now().Add(-time.Minute)
			}
		}
		return time.Now().Add(time.Minute)
	}
}

func TestAFastBatchWhoseDeadlinePassesMidBatchStopsWithItsPrefix(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprint("expired before call: ", before), func(t *testing.T) {
			_, url := testnats.Start(t)
			client := batchClient(t, url)
			deadline := stopAfterThird(t, client, nil)
			wantSent := 3
			if before {
				deadline = func() time.Time { return time.Now().Add(-time.Minute) }
				wantSent = 0
			}
			items := batchItems(20)
			outcome := testwait.Receive(t, "deadline outcome", client.WindowUntil(deadline).PublishBatchAsync(t.Context(), items).Outcome)
			if !errors.Is(outcome.Err, bus.ErrWindowDeadline) || outcome.Sent != wantSent || outcome.Stored > wantSent {
				t.Fatalf("deadline batch = %+v, want deadline with Sent %d", outcome, wantSent)
			}
			requireBatchPrefix(t, client, items, wantSent)
		})
	}
}

func TestAFastBatchWhoseDeadlinePassesAfterItsCommitIsCovered(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	var answers atomic.Int32
	client.ObserveAcknowledgedSends(func(time.Duration) { answers.Add(1) })
	deadline := func() time.Time {
		if answers.Load() >= 2 {
			return time.Now().Add(-time.Minute)
		}
		return time.Now().Add(time.Minute)
	}
	items := batchItems(20)
	requireBatchCovered(t, testwait.Receive(t, "batch answered before its deadline", client.WindowUntil(deadline).PublishBatchAsync(t.Context(), items).Outcome), 20)
	requireBatchPrefix(t, client, items, 20)
}

func TestAFastBatchWhoseContextEndsSendsNoMore(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	items := batchItems(20)
	w := client.WindowUntil(stopAfterThird(t, client, cancel))
	outcome := testwait.Receive(t, "cancelled batch outcome", w.PublishBatchAsync(ctx, items).Outcome)
	if !errors.Is(outcome.Err, context.Canceled) || outcome.Sent != 3 || outcome.Stored > 3 {
		t.Fatalf("cancelled batch = %+v, want canceled with Sent 3", outcome)
	}
	requireBatchPrefix(t, client, items, 3)
}

func TestAFastBatchWhoseConnectionIsCutAnswersUnavailable(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client := batchClient(t, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond))
	items := batchItems(20)
	held := proxy.Withhold(items[19].Topic, items[19].Payload)
	defer held.Release()
	answer := client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome
	testwait.Receive(t, "commit withheld", held.Held())
	proxy.Cut()
	outcome := testwait.Receive(t, "cut batch outcome", answer)
	if !errors.Is(outcome.Err, bus.ErrUnavailable) && !errors.Is(outcome.Err, bus.ErrBatchStopped) {
		t.Fatalf("cut batch = %+v, want unavailable or stopped", outcome)
	}
	proxy.Restore()
	var info *nats.StreamInfo
	testwait.Until(t, "the reconnected client to read the stream", func() (error, bool) {
		var err error
		info, err = client.JS().StreamInfo(bus.Stream)
		return err, err == nil
	})
	if info.State.Msgs < uint64(outcome.Stored) || info.State.Msgs > 20 {
		t.Fatalf("stored %d, outcome %+v", info.State.Msgs, outcome)
	}
	requireBatchPrefix(t, client, items, int(info.State.Msgs))
}

// A batch waits for the answer to its first message alone. The proxy holds the first batch's commit,
// so that batch stays open, and holds every answer of the server from the second batch's first one on:
// the stream still stores the whole second batch, which a batch that waited for further flow
// acknowledgements would leave cut short, and the second batch is covered while the first is open.
func TestAFastBatchBesideAnotherOpenOneDoesNotStall(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client := batchClient(t, proxy.URL())
	items := batchItems(300)
	other := batchItems(300)
	for i := range other {
		other[i].Topic = "notifications.dispatch.issue.T-2.message.created"
		other[i].EventID += "-other"
		other[i].DedupeKey += "-other"
	}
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
	held := proxy.Withhold(items[299].Topic, items[299].Payload)
	defer held.Release()
	first := client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome
	testwait.Receive(t, "first commit held open", held.Held())
	second := client.WindowUntil(nil).PublishBatchAsync(t.Context(), other).Outcome
	testwait.Until(t, "the stream to store the whole second batch, every answer after its first held", func() (uint64, bool) {
		info, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: other[0].Topic})
		if err != nil {
			t.Fatal(err)
		}
		stored := info.State.Subjects[other[0].Topic]
		return stored, stored == uint64(len(other))
	})
	proxy.Restore()
	requireBatchCovered(t, testwait.Receive(t, "second batch", second), len(other))
	select {
	case outcome := <-first:
		t.Fatalf("control: the first batch ended %+v before its commit was released, want it open beside the second", outcome)
	default:
	}
	held.Release()
	requireBatchCovered(t, testwait.Receive(t, "first batch", first), len(items))
	if after := client.Conn.NumSubscriptions(); after != before {
		t.Fatalf("subscriptions = %d, want original %d", after, before)
	}
}

func TestAFastBatchThatStopsLeavesNoSubscription(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"refused midway", "deadline", "connection lost between messages"} {
		t.Run(stop, func(t *testing.T) {
			_, url := testnats.Start(t)
			proxy := testnats.StartProxy(t, url)
			client := batchClient(t, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond))
			items := batchItems(20)
			var until func() time.Time
			var cut func()
			switch stop {
			case "refused midway":
				items[4].Payload = strings.Repeat("p", 4096)
				bustest.SetStreamMaxMsgSize(t, client.Conn, 2048)
			case "deadline":
				until = stopAfterThird(t, client, nil)
			default:
				reached, resume := make(chan struct{}), make(chan struct{})
				resumed := sync.OnceFunc(func() { close(resume) })
				t.Cleanup(resumed)
				var firstAnswered atomic.Bool
				client.ObserveAcknowledgedSends(func(time.Duration) { firstAnswered.Store(true) })
				var checked atomic.Int32
				until = func() time.Time {
					if firstAnswered.Load() && checked.Add(1) == 3 {
						close(reached)
						<-resume
					}
					return time.Now().Add(time.Hour)
				}
				cut = func() {
					testwait.Receive(t, "the third check after the first answer", reached)
					proxy.Cut()
					testwait.Until(t, "the client to see its connection lost", func() (bool, bool) {
						up := client.Connected()
						return up, !up
					})
					resumed()
				}
			}
			before := client.Conn.NumSubscriptions()
			answer := client.WindowUntil(until).PublishBatchAsync(t.Context(), items).Outcome
			if cut != nil {
				cut()
			}
			outcome := testwait.Receive(t, "stopped batch", answer)
			if outcome.Err == nil {
				t.Fatal("batch did not stop")
			}
			if cut != nil {
				proxy.Restore()
				testwait.Until(t, "the subscriptions once reconnected", func() (int, bool) {
					after := client.Conn.NumSubscriptions()
					return after, client.Connected() && after == before
				})
				return
			}
			if after := client.Conn.NumSubscriptions(); after != before {
				t.Fatalf("stopped batch left subscriptions %d, want %d", after, before)
			}
		})
	}
}

func TestAFastBatchTakesAtMostMaxBatchMessages(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := batchClient(t, url)
	items := batchItems(bus.MaxBatchMessages + 1)
	w := client.WindowUntil(nil)
	outcome := testwait.Receive(t, "an overlong batch", w.PublishBatchAsync(t.Context(), items).Outcome)
	if !errors.Is(outcome.Err, bus.ErrBatchStopped) || outcome.Sent != 0 {
		t.Fatalf("batch of %d = %+v, want an unsent stop", len(items), outcome)
	}
	requireBatchCovered(t, testwait.Receive(t, "a batch of the most messages", w.PublishBatchAsync(t.Context(), items[:bus.MaxBatchMessages]).Outcome), bus.MaxBatchMessages)
}

func TestAFastBatchWhoseCommitAnswerIsLostAnswersNotAcknowledged(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client := batchClient(t, proxy.URL(), bus.WithPublishAcknowledgementClock(batchWait{300 * time.Millisecond}))
	items := batchItems(20)
	held := proxy.WithholdPublishAck(bus.Stream, 20)
	defer held.Release()
	outcome := testwait.Receive(t, "unanswered commit", client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
	testwait.Receive(t, "commit answer held", held.Held())
	if !errors.Is(outcome.Err, bus.ErrNotAcknowledged) {
		t.Fatalf("lost commit outcome = %+v, want not acknowledged", outcome)
	}
	requireBatchPrefix(t, client, items, 20)
}
