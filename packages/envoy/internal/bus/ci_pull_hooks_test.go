//go:build testhooks

package bus

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

var notificationReplyReadsHeld sync.Map

var holdingNotificationReplyReads = sync.OnceFunc(func() {
	read := func(consumer, inbox string, replies *notificationReplies) {
		if hold, ok := notificationReplyReadsHeld.Load(consumer); ok {
			hold.(func(string, *notificationReplies))(inbox, replies)
		}
	}
	notificationReplyRead.Store(&read)
})

type heldNotificationRead struct {
	inbox string
}

func probeInbox(t *testing.T, pull *NotificationPull, inbox string) *nats.Subscription {
	t.Helper()
	probe, err := pull.watch.conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe a probe to the pull's inbox on its connection: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := pull.watch.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the probe's subscription: %v", err)
	}
	return probe
}

func reachedThePullsConnection(t *testing.T, pull *NotificationPull, probe *nats.Subscription, what, status string) {
	t.Helper()
	for {
		msg, err := probe.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("%s did not reach the pull's connection: %v", what, err)
		}
		if got, _ := pullStatus(msg); got == status {
			break
		}
	}
	if err := pull.watch.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the pull's connection after %s: %v", what, err)
	}
}

func TestANotificationPullReadsTheDeliveryQueuedBehindAHeartbeatBeforeItsCallerEnded(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	const reader = "ci-wait-queued-reader"
	const subject = "notifications.github.octo-org.octo-repo.pr.43.checks"
	ctx := rowWait(t)
	pull, err := client.CreateNotificationPull(ctx, jetstream.ConsumerConfig{
		Name: reader, FilterSubject: subject, DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	holdingNotificationReplyReads()
	reached, goOn := make(chan heldNotificationRead, 1), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	var once sync.Once
	notificationReplyReadsHeld.Store(reader, func(inbox string, _ *notificationReplies) {
		once.Do(func() {
			reached <- heldNotificationRead{inbox: inbox}
			<-goOn
		})
	})
	t.Cleanup(func() { notificationReplyReadsHeld.Delete(reader) })
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		msg *nats.Msg
		err error
	}
	answers := make(chan answer, 1)
	expires := testwait.UntilGiveUp(t)
	go func() {
		msg, err := pull.Next(caller, expires)
		answers <- answer{msg, err}
	}()
	held := testwait.Receive(t, "the pull to reach the read of its replies", reached)
	probe := probeInbox(t, pull, held.inbox)
	forger := testnats.Connect(t, testnats.URL(t))
	if err := forger.PublishMsg(&nats.Msg{Subject: held.inbox, Header: nats.Header{"Status": {pullStatusHeartbeat}, "Description": {"Idle Heartbeat"}}}); err != nil {
		t.Fatalf("send a heartbeat to the pull's inbox: %v", err)
	}
	reachedThePullsConnection(t, pull, probe, "the heartbeat", pullStatusHeartbeat)
	ack, err := client.PublishAckWithin(ctx, contracts.Envelope{
		EventID: "evt-queued-settlement", Source: "github", SourceEventID: "queued-settlement",
		Topic: subject, DedupeKey: "github.queued-settlement", IssuedAt: 1,
		PayloadSummary: "checks settled", Payload: `{"kind":"checks"}`, TraceID: "trace",
	})
	if err != nil {
		t.Fatalf("publish the settlement: %v", err)
	}
	reachedThePullsConnection(t, pull, probe, "the settlement behind the heartbeat", "")
	cancel()
	testwait.Quiet(t, "the answer of a notification pull whose caller ended while a delivery was queued for it", answers, time.Second,
		"the pull waits for its worker, which the test holds at the read of its replies; no state shows that wait, and a pull that gave up on its caller's end answers at once")
	proceed()
	got := testwait.Receive(t, "the notification pull to answer once its worker read its replies", answers)
	if got.err != nil || got.msg == nil {
		t.Fatalf("a notification pull whose caller ended after a heartbeat and then its delivery were queued answered %v, %v, want the delivery", got.msg, got.err)
	}
	meta, err := got.msg.Metadata()
	if err != nil || meta.Consumer != reader || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("a notification pull whose caller ended after a heartbeat and then its delivery were queued answered metadata %+v (%v), want %s at stream sequence %d", meta, err, reader, ack.Sequence)
	}
}

func TestANotificationPullKeepsItsDeliveryBehindEachHeartbeatItsExpiryAllows(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	const reader = "ci-wait-heartbeats-reader"
	const subject = "notifications.github.octo-org.octo-repo.pr.44.checks"
	const expires = 700 * time.Second
	const heartbeats = int(expires / (5 * time.Second))
	ctx := rowWait(t)
	pull, err := client.CreateNotificationPull(ctx, jetstream.ConsumerConfig{
		Name: reader, FilterSubject: subject, DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	holdingNotificationReplyReads()
	reached, goOn := make(chan heldNotificationRead, 1), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	var once sync.Once
	notificationReplyReadsHeld.Store(reader, func(inbox string, _ *notificationReplies) {
		once.Do(func() {
			reached <- heldNotificationRead{inbox: inbox}
			<-goOn
		})
	})
	t.Cleanup(func() { notificationReplyReadsHeld.Delete(reader) })
	type answer struct {
		msg *nats.Msg
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		msg, err := pull.Next(ctx, expires)
		answers <- answer{msg, err}
	}()
	held := testwait.Receive(t, "the pull to reach the read of its replies", reached)
	probe := probeInbox(t, pull, held.inbox)
	forger := testnats.Connect(t, testnats.URL(t))
	for range heartbeats {
		if err := forger.PublishMsg(&nats.Msg{Subject: held.inbox, Header: nats.Header{"Status": {pullStatusHeartbeat}, "Description": {"Idle Heartbeat"}}}); err != nil {
			t.Fatalf("send a heartbeat to the pull's inbox: %v", err)
		}
	}
	ack, err := client.PublishAckWithin(ctx, contracts.Envelope{
		EventID: "evt-heartbeats-settlement", Source: "github", SourceEventID: "heartbeats-settlement",
		Topic: subject, DedupeKey: "github.heartbeats-settlement", IssuedAt: 1,
		PayloadSummary: "checks settled", Payload: `{"kind":"checks"}`, TraceID: "trace",
	})
	if err != nil {
		t.Fatalf("publish the settlement: %v", err)
	}
	reachedThePullsConnection(t, pull, probe, fmt.Sprintf("the settlement behind %d heartbeats", heartbeats), "")
	proceed()
	got := testwait.Receive(t, "the notification pull to answer once its worker read its replies", answers)
	if got.err != nil || got.msg == nil {
		t.Fatalf("a notification pull whose worker was held while %d heartbeats and then its delivery were queued answered %v, %v, want the delivery", heartbeats, got.msg, got.err)
	}
	meta, err := got.msg.Metadata()
	if err != nil || meta.Consumer != reader || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("a notification pull whose worker was held while %d heartbeats and then its delivery were queued answered metadata %+v (%v), want %s at stream sequence %d", heartbeats, meta, err, reader, ack.Sequence)
	}
}

type heldForeignLine struct {
	reached chan struct{}
	release <-chan struct{}
	once    *sync.Once
}

func (h heldForeignLine) Enabled(context.Context, slog.Level) bool { return true }

func (h heldForeignLine) Handle(_ context.Context, record slog.Record) error {
	if record.Message == natsconn.ForeignDeliveryLine {
		h.once.Do(func() { close(h.reached) })
		<-h.release
	}
	return nil
}

func (h heldForeignLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h heldForeignLine) WithGroup(string) slog.Handler { return h }

func TestANotificationPullEndsWithItsCallerWhileItsLoggerHoldsTheLineOfAForeignDelivery(t *testing.T) {
	t.Parallel()
	logged, release := make(chan struct{}), make(chan struct{})
	client := ciPullClient(t, false, WithLogger(slog.New(heldForeignLine{reached: logged, release: release, once: new(sync.Once)})))
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	const reader = "ci-wait-held-logger-reader"
	const subject = "notifications.github.octo-org.octo-repo.pr.45.checks"
	ctx := rowWait(t)
	pull, err := client.CreateNotificationPull(ctx, jetstream.ConsumerConfig{
		Name: reader, FilterSubject: subject, DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	holdingNotificationReplyReads()
	reached, goOn := make(chan heldNotificationRead, 1), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	var once sync.Once
	notificationReplyReadsHeld.Store(reader, func(inbox string, _ *notificationReplies) {
		once.Do(func() {
			reached <- heldNotificationRead{inbox: inbox}
			<-goOn
		})
	})
	t.Cleanup(func() { notificationReplyReadsHeld.Delete(reader) })
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		msg *nats.Msg
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		msg, err := pull.Next(caller, testwait.UntilGiveUp(t))
		answers <- answer{msg, err}
	}()
	held := testwait.Receive(t, "the pull to reach the read of its replies", reached)
	probe := probeInbox(t, pull, held.inbox)
	forger := testnats.Connect(t, testnats.URL(t))
	foreign := "$JS.ACK." + Stream + ".another-reader.1.1.1.1700000000000000000.0"
	if err := forger.PublishMsg(&nats.Msg{Subject: held.inbox, Reply: foreign, Data: []byte(`{}`)}); err != nil {
		t.Fatalf("send another consumer's delivery to the pull's inbox: %v", err)
	}
	reachedThePullsConnection(t, pull, probe, "the other consumer's delivery", "")
	proceed()
	testwait.Receive(t, "the pull's logger to take the line for the other consumer's delivery", logged)
	cancel()
	select {
	case got := <-answers:
		if got.err == nil {
			t.Fatalf("a notification pull whose caller ended while its logger held the line for another consumer's delivery answered %v with no error, want the end of its caller", got.msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("a notification pull whose caller ended while its logger held the line for another consumer's delivery did not answer within 2s, want it to end with its caller")
	}
	let()
}

var notificationRepliesEmptyHeld sync.Map

var holdingEmptyNotificationReads = sync.OnceFunc(func() {
	empty := func(ctx context.Context, replies *notificationReplies) {
		if hold, ok := notificationRepliesEmptyHeld.Load(replies); ok {
			hold.(func(context.Context, *notificationReplies))(ctx, replies)
		}
	}
	notificationRepliesEmpty.Store(&empty)
})

type heldEmptyNotificationRead struct {
	ctx context.Context
}

const emptyReadRounds = 16

func TestANotificationPullReadsTheDeliveryQueuedBetweenItsEmptyReadAndItsEnd(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	ctx := rowWait(t)
	for round := range emptyReadRounds {
		pullReadsTheDeliveryQueuedBetweenItsEmptyReadAndItsEnd(t, ctx, client, round)
	}
}

func pullReadsTheDeliveryQueuedBetweenItsEmptyReadAndItsEnd(t *testing.T, ctx context.Context, client *Client, round int) {
	t.Helper()
	reader := fmt.Sprintf("ci-wait-queued-after-empty-read-%d", round)
	subject := fmt.Sprintf("notifications.github.octo-org.octo-repo.pr.%d.checks", 44+round)
	pull, err := client.CreateNotificationPull(ctx, jetstream.ConsumerConfig{
		Name: reader, FilterSubject: subject, DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	holdingNotificationReplyReads()
	holdingEmptyNotificationReads()
	reached, goOn, inboxes := make(chan heldEmptyNotificationRead, 1), make(chan struct{}), make(chan string, 1)
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	var once sync.Once
	held := func(readCtx context.Context, _ *notificationReplies) {
		once.Do(func() {
			reached <- heldEmptyNotificationRead{ctx: readCtx}
			<-goOn
		})
	}
	var registered sync.Map
	notificationReplyReadsHeld.Store(reader, func(inbox string, replies *notificationReplies) {
		registered.Store(replies, struct{}{})
		notificationRepliesEmptyHeld.Store(replies, held)
		select {
		case inboxes <- inbox:
		default:
		}
	})
	t.Cleanup(func() {
		notificationReplyReadsHeld.Delete(reader)
		registered.Range(func(replies, _ any) bool {
			notificationRepliesEmptyHeld.Delete(replies)
			return true
		})
	})
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		msg *nats.Msg
		err error
	}
	answers := make(chan answer, 1)
	expires := testwait.UntilGiveUp(t)
	go func() {
		msg, err := pull.Next(caller, expires)
		answers <- answer{msg, err}
	}()
	empty := testwait.Receive(t, "the pull to find its replies empty", reached)
	probe := probeInbox(t, pull, testwait.Receive(t, "the inbox of the pull", inboxes))
	ack, err := client.PublishAckWithin(ctx, contracts.Envelope{
		EventID: fmt.Sprintf("evt-settlement-after-empty-read-%d", round), Source: "github", SourceEventID: fmt.Sprintf("settlement-after-empty-read-%d", round),
		Topic: subject, DedupeKey: fmt.Sprintf("github.settlement-after-empty-read-%d", round), IssuedAt: 1,
		PayloadSummary: "checks settled", Payload: `{"kind":"checks"}`, TraceID: "trace",
	})
	if err != nil {
		t.Fatalf("publish the settlement: %v", err)
	}
	reachedThePullsConnection(t, pull, probe, "the settlement after the pull's empty read", "")
	cancel()
	testwait.Receive(t, "the context of the pull's read to end", empty.ctx.Done())
	proceed()
	got := testwait.Receive(t, "the notification pull to answer once its read goes on", answers)
	if got.err != nil || got.msg == nil {
		t.Fatalf("round %d: a notification pull whose delivery was queued between its empty read and the end of its caller answered %v, %v, want the delivery", round, got.msg, got.err)
	}
	meta, err := got.msg.Metadata()
	if err != nil || meta.Consumer != reader || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("round %d: a notification pull whose delivery was queued between its empty read and the end of its caller answered metadata %+v (%v), want %s at stream sequence %d", round, meta, err, reader, ack.Sequence)
	}
	later, err := client.PublishAckWithin(ctx, contracts.Envelope{
		EventID: fmt.Sprintf("evt-settlement-after-the-ended-pull-%d", round), Source: "github", SourceEventID: fmt.Sprintf("settlement-after-the-ended-pull-%d", round),
		Topic: subject, DedupeKey: fmt.Sprintf("github.settlement-after-the-ended-pull-%d", round), IssuedAt: 2,
		PayloadSummary: "checks settled again", Payload: `{"kind":"checks"}`, TraceID: "trace",
	})
	if err != nil {
		t.Fatalf("publish the later settlement: %v", err)
	}
	next, err := pull.Next(ctx, expires)
	if err != nil || next == nil {
		t.Fatalf("the next pull of %s after the one whose caller ended answered %v, %v, want the later settlement", reader, next, err)
	}
	if meta, err := next.Metadata(); err != nil || meta.Consumer != reader || meta.Sequence.Stream != later.Sequence || meta.Sequence.Consumer != 2 {
		t.Fatalf("the next pull of %s after the one whose caller ended answered metadata %+v (%v), want its second delivery, the later settlement at stream sequence %d", reader, meta, err, later.Sequence)
	}
}
