package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const captureTestToken = "0123456789abcdef0123456789abcdef"

func captureConsumers(t *testing.T, url string) *bus.SessionConsumers {
	t.Helper()
	consumers, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers
}

func runningCapture(t *testing.T, consumers *bus.SessionConsumers, clk clock.Clock) *relayCapture {
	t.Helper()
	c := newRelayCapture(consumers, relayInboxPrefix(consumers.NewInbox()), clk, logging.NewWithWriter("test", io.Discard))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go c.run(ctx)
	c.follow(captureTestToken)
	return c
}

func deliveryCopy(t *testing.T, c *relayCapture, consumer string, seq uint64, data []byte) *natsgo.Msg {
	t.Helper()
	return deliveryCopyAt(t, c, consumer, seq, 1000+seq, data)
}

func deliveryCopyAt(t *testing.T, c *relayCapture, consumer string, seq, stream uint64, data []byte) *natsgo.Msg {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.held[consumer]
	if held == nil || held.sub == nil {
		t.Fatalf("the capture holds no subscription to %s", consumer)
	}
	return &natsgo.Msg{Subject: "notifications.agent.ses_captured", Data: data, Sub: held.sub,
		Reply: fmt.Sprintf("$JS.ACK.%s.%s.1.%d.%d.%d.0", bus.Stream, consumer, stream, seq, time.Now().UnixNano())}
}

func requireCopies(t *testing.T, c *relayCapture, consumer string, from, through uint64, want bool) {
	t.Helper()
	pending := bus.PendingDeliveries{FloorConsumer: from, FloorStream: 1000 + from, LastConsumer: through, LastStream: 1000 + through, Messages: through - from}
	copies, held := c.copiesOf(testwait.Context(t), consumer, pending)
	if held != want {
		t.Fatalf("the capture holds every copy of %s above %d through %d: %v, want %v", consumer, from, through, held, want)
	}
	if !held {
		return
	}
	if len(copies) != int(through-from) {
		t.Fatalf("the capture answered %d copies of %s above %d through %d, want %d", len(copies), consumer, from, through, through-from)
	}
	for i, msg := range copies {
		if meta, err := msg.Metadata(); err != nil || meta.Sequence.Consumer != from+1+uint64(i) {
			t.Fatalf("copy %d of %s is %+v (%v), want the delivery of consumer sequence %d", i+1, consumer, meta, err, from+1+uint64(i))
		}
	}
}

func TestTheRelayCaptureAnswersEachCopyOfARangeOrNone(t *testing.T) {
	t.Parallel()
	const consumer = "s-ses_captured"
	for _, row := range []struct {
		name     string
		recorded []uint64
		late     uint64
		other    bool
		through  uint64
		want     bool
	}{
		{name: "every copy", recorded: []uint64{1, 2, 3}, through: 3, want: true},
		{name: "a copy missing", recorded: []uint64{1, 3}, through: 3},
		{name: "a copy missing below the last held", recorded: []uint64{1, 3, 4}, through: 3},
		{name: "the last copy on its way", recorded: []uint64{1}, late: 2, through: 2, want: true},
		{name: "control: the last copy never comes", recorded: []uint64{1}, through: 2},
		{name: "a copy on another inbox", recorded: []uint64{1}, other: true, through: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := runningCapture(t, captureConsumers(t, testnats.URL(t)), clock.Real())
			c.want(consumer, true)
			for _, seq := range row.recorded {
				c.record(deliveryCopy(t, c, consumer, seq, []byte("copy")))
			}
			if row.other {
				other, err := c.consumers.SubscribeCopies(c.prefix+".another."+consumer, func(*natsgo.Msg) {})
				if err != nil {
					t.Fatalf("subscribe another inbox: %v", err)
				}
				msg := deliveryCopy(t, c, consumer, 2, []byte("copy"))
				msg.Sub = other
				c.record(msg)
			}
			if row.late > 0 {
				msg := deliveryCopy(t, c, consumer, row.late, []byte("copy"))
				time.AfterFunc(50*time.Millisecond, func() { c.offer(msg) })
			}
			requireCopies(t, c, consumer, 0, row.through, row.want)
		})
	}
}

// The capture keeps the copies of each consumer's last relayCaptureDepth deliveries, none older
// than relayCaptureMaxAge, and holds at most relayCaptureBytes in all: the copies it keeps, and the
// copies its queue holds for it to record, counted by size. A range that reaches past what it
// keeps is not held, so the relay's restart does not adopt the consumer's requests on it
// (TestARelayStartPastTheCaptureBoundMakesTheConsumerAgain).
func TestTheRelayCaptureKeepsAtMost64CopiesFor60sIn64MiB(t *testing.T) {
	t.Parallel()
	if relayCaptureDepth != 64 || relayCaptureMaxAge != 60*time.Second || relayCaptureBytes != 64<<20 {
		t.Fatalf("the capture keeps %d copies for %s in %d bytes, want 64 for 60s in 64 MiB, the bound cmd/listener/README.md names", relayCaptureDepth, relayCaptureMaxAge, relayCaptureBytes)
	}
	fake := clocktest.New(time.Now())
	consumers := captureConsumers(t, testnats.URL(t))
	c := runningCapture(t, consumers, fake)

	t.Run("queue", func(t *testing.T) {
		var logs bytes.Buffer
		stopped := newRelayCapture(consumers, c.prefix, fake, logging.NewWithWriter("test", &logs))
		queuedCopy := func(seq uint64, data []byte) *natsgo.Msg {
			return &natsgo.Msg{Subject: "notifications.agent.ses_queued", Data: data, Reply: fmt.Sprintf("$JS.ACK.%s.s-ses_queued.1.%d.%d.0.0", bus.Stream, 1000+seq, seq)}
		}
		const queued = 16
		data := bytes.Repeat([]byte("q"), relayCaptureQueueBytes/queued-1024)
		for seq := uint64(1); seq <= queued+1; seq++ {
			stopped.offer(queuedCopy(seq, data))
		}
		if len(stopped.copies) != queued || stopped.queued.Load() > relayCaptureQueueBytes || stopped.drops.Load() != 1 {
			t.Fatalf("a capture that records nothing queues %d copies of %d bytes, %d bytes in all, and dropped %d; want %d copies, at most %d bytes, and 1 dropped", len(stopped.copies), len(data), stopped.queued.Load(), stopped.drops.Load(), queued, relayCaptureQueueBytes)
		}
		stopped.drainCopies()
		if len(stopped.copies) != 0 || stopped.queued.Load() != 0 {
			t.Fatalf("after its queue is read the capture counts %d copies and %d bytes queued, want none", len(stopped.copies), stopped.queued.Load())
		}
		stopped.copies = make(chan *natsgo.Msg, 1)
		first := queuedCopy(1, []byte("copy"))
		stopped.offer(first)
		stopped.offer(queuedCopy(2, []byte("copy")))
		if queuedBytes := stopped.queued.Load(); queuedBytes != int64(first.Size()) || stopped.drops.Load() != 2 {
			t.Fatalf("with its channel full the capture counts %d bytes queued and %d dropped, want the %d bytes of the one copy it holds and 2 dropped", queuedBytes, stopped.drops.Load(), first.Size())
		}
		if warned := bytes.Count(logs.Bytes(), []byte("relay capture dropped a copy of a relay delivery")); warned != 1 {
			t.Fatalf("the capture wrote %d warnings for 2 dropped copies within a minute, want 1", warned)
		}
		fake.Advance(time.Minute)
		stopped.offer(queuedCopy(3, []byte("copy")))
		if warned := bytes.Count(logs.Bytes(), []byte("relay capture dropped a copy of a relay delivery")); warned != 2 {
			t.Fatalf("the capture wrote %d warnings for a third dropped copy a minute later, want 2 in all", warned)
		}
	})

	t.Run("depth", func(t *testing.T) {
		const consumer = "s-ses_deep"
		c.want(consumer, true)
		for seq := uint64(1); seq <= relayCaptureDepth+1; seq++ {
			c.record(deliveryCopy(t, c, consumer, seq, []byte("copy")))
		}
		requireCopies(t, c, consumer, 0, relayCaptureDepth+1, false)
		requireCopies(t, c, consumer, 1, relayCaptureDepth+1, true)
		c.want(consumer, false)
	})

	t.Run("age", func(t *testing.T) {
		const consumer = "s-ses_old"
		c.want(consumer, true)
		for seq := uint64(1); seq <= 3; seq++ {
			c.record(deliveryCopy(t, c, consumer, seq, []byte("copy")))
		}
		fake.Advance(relayCaptureMaxAge + time.Second)
		requireCopies(t, c, consumer, 0, 3, false)
		c.record(deliveryCopy(t, c, consumer, 4, []byte("copy")))
		requireCopies(t, c, consumer, 0, 4, false)
		requireCopies(t, c, consumer, 3, 4, true)
		c.want(consumer, false)
	})

	t.Run("bytes", func(t *testing.T) {
		const first, second = "s-ses_large", "s-ses_crowded"
		c.want(first, true)
		c.want(second, true)
		large := bytes.Repeat([]byte("x"), 40<<20)
		c.record(deliveryCopy(t, c, first, 1, large))
		c.record(deliveryCopy(t, c, second, 1, large))
		requireCopies(t, c, first, 0, 1, true)
		requireCopies(t, c, second, 0, 1, false)
		c.record(deliveryCopy(t, c, first, 2, large))
		requireCopies(t, c, first, 0, 2, false)
		requireCopies(t, c, first, 1, 2, true)
		c.mu.Lock()
		kept := c.bytes
		c.mu.Unlock()
		if kept > relayCaptureHeldBytes || kept < 40<<20 {
			t.Fatalf("the capture keeps %d bytes, want the one copy of 40 MiB and no more than %d", kept, relayCaptureHeldBytes)
		}
	})
}

// One stored message on a subject many sessions follow reaches each of their requests at once, so
// the capture takes a copy for each consumer in one burst. Its queue holds every copy until the
// capture reads it: this capture reads it only once all of them came.
func TestTheRelayCaptureHoldsEachCopyOfOneMessageToManySessions(t *testing.T) {
	t.Parallel()
	const sessions = 128
	url := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, lost := captureConsumers(t, url), captureConsumers(t, url)
	c := newRelayCapture(consumers, relayInboxPrefix(consumers.NewInbox()), clock.Real(), logging.NewWithWriter("test", io.Discard))
	c.follow(captureTestToken)
	shared := []string{contracts.LegacyAgentSubject("ses_fan_out_shared")}
	names := make([]string, sessions)
	pulls := make([]*bus.SessionPull, sessions)
	for i := range sessions {
		sessionID := fmt.Sprintf("ses_fan_out_%d", i)
		made, err := consumers.Ensure(ctx, sessionID, shared, 0)
		if err != nil {
			t.Fatalf("ensure %s: %v", sessionID, err)
		}
		names[i] = made.Name
		c.want(made.Name, true)
		inbox, _ := c.inbox(made.Name, time.Now())
		if pulls[i], err = lost.Pull(ctx, sessionID, made.Name, bus.PullInbox(inbox)); err != nil {
			t.Fatalf("pull %s as the lost relay: %v", sessionID, err)
		}
		t.Cleanup(pulls[i].Stop)
		waitForWaitingRequest(t, consumers, sessionID)
	}
	ack, err := owner.JS().Publish(shared[0], []byte("to every session"))
	if err != nil {
		t.Fatalf("store the shared message: %v", err)
	}
	for i, pull := range pulls {
		if msg, err := pull.Next(ctx); err != nil || msg.StreamSeq != ack.Sequence {
			t.Fatalf("the lost relay's request of %s took %v (%v), want the shared message at %d", names[i], msg, err, ack.Sequence)
		}
	}
	if err := consumers.ReadDelivered(ctx); err != nil {
		t.Fatalf("read what the capture's connection was sent: %v", err)
	}
	c.drainCopies()
	pending := bus.PendingDeliveries{LastConsumer: 1, LastStream: ack.Sequence, Messages: 1}
	missing := 0
	for _, name := range names {
		if _, held, _ := c.copiesHeld(name, pending); !held {
			missing++
		}
	}
	if missing > 0 {
		t.Fatalf("the capture holds no copy of the shared message for %d of %d consumers, want a copy for each", missing, sessions)
	}
}

// A relay start adopts a consumer's waiting requests where the capture holds a copy of each
// delivery that awaits an acknowledgement, and seeds its pull with them. Past the capture's bound
// it makes the consumer again, as a relay did before adoption, and the session loses nothing.
func TestARelayStartPastTheCaptureBoundMakesTheConsumerAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		stored      int
		wantCreated bool
	}{
		{name: "within the bound", stored: 2},
		{name: "past the depth", stored: relayCaptureDepth + 1, wantCreated: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_take_over"
			url := testnats.URL(t)
			ctx := testwait.Context(t)
			owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			consumers, lost := captureConsumers(t, url), captureConsumers(t, url)
			filters := []string{contracts.LegacyAgentSubject(sessionID)}
			made, err := consumers.Ensure(ctx, sessionID, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			c := runningCapture(t, consumers, clock.Real())
			c.want(made.Name, true)
			inbox, _ := c.inbox(made.Name, time.Now())

			stored := make([]uint64, 0, row.stored)
			for i := range row.stored {
				ack, err := owner.JS().Publish(filters[0], fmt.Appendf(nil, "message %d", i+1))
				if err != nil {
					t.Fatalf("store message %d: %v", i+1, err)
				}
				stored = append(stored, ack.Sequence)
			}
			lostPull, err := lost.Pull(ctx, sessionID, made.Name, bus.PullInbox(inbox))
			if err != nil {
				t.Fatalf("pull as the lost relay: %v", err)
			}
			t.Cleanup(lostPull.Stop)
			for i := range stored {
				if _, err := lostPull.Next(ctx); err != nil {
					t.Fatalf("the lost relay takes message %d: %v", i+1, err)
				}
			}
			if info, err := consumers.Info(ctx, sessionID); err != nil || info.NumWaiting == 0 || info.NumAckPending != len(stored) {
				t.Fatalf("the consumer the lost relay left = %+v, %v; want a request waiting and the %d messages it took unconfirmed", info, err, len(stored))
			}

			m := &sessionRelays{delivery: &sessionDelivery{consumers: consumers}}
			adoption, err := m.adoptPull(ctx, sessionID, made.Name, inbox, true)
			if err != nil {
				t.Fatalf("adopting pull: %v", err)
			}
			start, err := consumers.RestartAtFloorDroppingRequests(ctx, sessionID, filters, adoption.restartOptions(c, made.Name)...)
			wantHeld := uint64(len(stored))
			if row.wantCreated {
				wantHeld = 0
			}
			if err != nil || start.Created != row.wantCreated || start.HeldThrough != wantHeld {
				t.Fatalf("restart = %+v, %v; want created %v, held through %d", start, err, row.wantCreated, wantHeld)
			}
			pull, err := adoption.begin(ctx, start)
			if err != nil {
				t.Fatalf("begin the adopted pull: %v", err)
			}
			if (pull == nil) != row.wantCreated {
				t.Fatalf("the adoption answered pull %v for a restart that made the consumer again: %v", pull != nil, start.Created)
			}
			if pull == nil {
				if pull, err = consumers.Pull(ctx, sessionID, start.Name, bus.PullInbox(inbox), bus.PullRequeued(start.Requeued)); err != nil {
					t.Fatalf("pull the consumer made again: %v", err)
				}
			}
			t.Cleanup(pull.Stop)
			for i, seq := range stored {
				msg, err := pull.Next(ctx)
				if err != nil || msg.StreamSeq != seq {
					t.Fatalf("message %d after the restart is the one stored at %d (%v), want the one at %d", i+1, msg.StreamSeq, err, seq)
				}
			}
		})
	}
}

// The capture answers copies only of the deliveries that await an acknowledgement on the consumer
// the restart read: a delivery of a consumer sequence that does not rise is one of a consumer made
// again, and drops every copy of the one before. Each copy is of a message delivered before in
// the range or of a stream sequence above any before, from above the consumer's ack floor to its
// last delivery, and the copies are of as many messages as await an acknowledgement.
func TestTheRelayCaptureHoldsOnlyTheConsumersLastIncarnation(t *testing.T) {
	t.Parallel()
	const consumer = "s-ses_incarnation"
	type copied struct{ seq, stream uint64 }
	for _, row := range []struct {
		name     string
		recorded []copied
		pending  bus.PendingDeliveries
		want     []copied
	}{
		{name: "the consumer made again", recorded: []copied{{1, 1001}, {2, 1002}, {3, 1003}, {1, 1004}, {2, 1005}},
			pending: bus.PendingDeliveries{FloorStream: 1003, LastConsumer: 2, LastStream: 1005, Messages: 2}, want: []copied{{1, 1004}, {2, 1005}}},
		{name: "control: the same incarnation", recorded: []copied{{1, 1001}, {2, 1002}, {3, 1003}},
			pending: bus.PendingDeliveries{FloorConsumer: 1, FloorStream: 1001, LastConsumer: 3, LastStream: 1003, Messages: 2}, want: []copied{{2, 1002}, {3, 1003}}},
		{name: "copies of the incarnation before only", recorded: []copied{{1, 1001}, {2, 1002}},
			pending: bus.PendingDeliveries{FloorStream: 1002, LastConsumer: 2, LastStream: 1004, Messages: 2}},
		{name: "a copy at or below the ack floor's stream sequence", recorded: []copied{{1, 1001}, {2, 1004}},
			pending: bus.PendingDeliveries{FloorStream: 1002, LastConsumer: 2, LastStream: 1004, Messages: 2}},
		{name: "a last copy past the stream sequence the consumer reports", recorded: []copied{{1, 1003}, {2, 1005}},
			pending: bus.PendingDeliveries{FloorStream: 1002, LastConsumer: 2, LastStream: 1004, Messages: 2}},
		{name: "a last copy below the stream sequence a replicated consumer reports", recorded: []copied{{1, 1003}, {2, 1004}},
			pending: bus.PendingDeliveries{FloorStream: 1002, LastConsumer: 2, LastStream: 1006, Messages: 2}, want: []copied{{1, 1003}, {2, 1004}}},
		{name: "a message delivered again", recorded: []copied{{1, 1003}, {2, 1004}, {3, 1003}},
			pending: bus.PendingDeliveries{FloorStream: 1002, LastConsumer: 3, LastStream: 1004, Messages: 2}, want: []copied{{3, 1003}, {2, 1004}}},
		{name: "a message acknowledged out of order", recorded: []copied{{1, 1003}, {2, 1004}},
			pending: bus.PendingDeliveries{FloorStream: 1002, LastConsumer: 2, LastStream: 1004, Messages: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := runningCapture(t, captureConsumers(t, testnats.URL(t)), clock.Real())
			c.want(consumer, true)
			for _, r := range row.recorded {
				c.record(deliveryCopyAt(t, c, consumer, r.seq, r.stream, []byte("copy")))
			}
			copies, held := c.copiesOf(testwait.Context(t), consumer, row.pending)
			if held != (row.want != nil) {
				t.Fatalf("the capture holds every pending delivery of %+v: %v, want %v", row.pending, held, row.want != nil)
			}
			var got []copied
			for _, msg := range copies {
				meta, err := msg.Metadata()
				if err != nil {
					t.Fatalf("copy metadata: %v", err)
				}
				got = append(got, copied{meta.Sequence.Consumer, meta.Sequence.Stream})
			}
			if fmt.Sprint(got) != fmt.Sprint(row.want) {
				t.Fatalf("the capture answered copies of consumer and stream sequences %v, want %v", got, row.want)
			}
		})
	}
}

// A closed capture holds no subscription and no copy, and subscribes no consumer again.
func TestAClosedRelayCaptureEndsItsSubscriptions(t *testing.T) {
	t.Parallel()
	const consumer = "s-ses_closed"
	c := runningCapture(t, captureConsumers(t, testnats.URL(t)), clock.Real())
	c.want(consumer, true)
	c.record(deliveryCopy(t, c, consumer, 1, []byte("copy")))
	c.mu.Lock()
	sub := c.held[consumer].sub
	c.mu.Unlock()
	if sub == nil || !sub.IsValid() {
		t.Fatalf("the capture holds no subscription to %s before its close", consumer)
	}
	c.close()
	c.want("s-ses_after_close", true)
	c.follow("fedcba9876543210fedcba9876543210")
	c.trim()
	c.mu.Lock()
	held, size := len(c.held), c.bytes
	c.mu.Unlock()
	if sub.IsValid() || held != 0 || size != 0 {
		t.Fatalf("after its close the capture's subscription is valid %v, it holds %d consumers and %d bytes; want none", sub.IsValid(), held, size)
	}
	if _, adopt := c.inbox(consumer, time.Now().Add(time.Hour)); adopt {
		t.Fatalf("a closed capture answers that a relay of %s adopts its requests", consumer)
	}
}

// A capture told that no lineage holds the lease, as a standby is once an earlier build's pod holds
// it, ends every subscription and drops every copy, names no inbox, and subscribes again once told
// of a lineage.
func TestARelayCaptureThatFollowsNoLineageEndsItsSubscriptions(t *testing.T) {
	t.Parallel()
	const consumer = "s-ses_unfollowed"
	c := runningCapture(t, captureConsumers(t, testnats.URL(t)), clock.Real())
	c.want(consumer, true)
	c.record(deliveryCopy(t, c, consumer, 1, []byte("copy")))
	c.mu.Lock()
	sub := c.held[consumer].sub
	c.mu.Unlock()
	if sub == nil || !sub.IsValid() {
		t.Fatalf("the capture holds no subscription to %s while it follows a lineage", consumer)
	}
	c.follow("")
	c.trim()
	c.mu.Lock()
	held, size := len(c.held), c.bytes
	c.mu.Unlock()
	if sub.IsValid() || held != 0 || size != 0 {
		t.Fatalf("after it follows no lineage the capture's subscription is valid %v, it holds %d consumers and %d bytes; want none", sub.IsValid(), held, size)
	}
	if subject, adopt := c.inbox(consumer, time.Now().Add(time.Hour)); subject != "" || adopt {
		t.Fatalf("a capture that follows no lineage names inbox %q for %s, adopt %v; want none", subject, consumer, adopt)
	}
	c.follow(captureTestToken)
	if subject, _ := c.inbox(consumer, time.Now()); subject == "" {
		t.Fatalf("a capture that follows a lineage again names no inbox for %s", consumer)
	}
}
