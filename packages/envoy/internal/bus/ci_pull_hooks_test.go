//go:build testhooks

package bus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	inbox   string
	replies *notificationReplies
}

func queuedWithStatus(replies *notificationReplies, want string) bool {
	replies.mu.Lock()
	defer replies.mu.Unlock()
	for _, msg := range replies.queued {
		if status, _ := pullStatus(msg); status == want {
			return true
		}
	}
	return false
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
	notificationReplyReadsHeld.Store(reader, func(inbox string, replies *notificationReplies) {
		once.Do(func() {
			reached <- heldNotificationRead{inbox: inbox, replies: replies}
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
	forger := testnats.Connect(t, testnats.URL(t))
	if err := forger.PublishMsg(&nats.Msg{Subject: held.inbox, Header: nats.Header{"Status": {pullStatusHeartbeat}, "Description": {"Idle Heartbeat"}}}); err != nil {
		t.Fatalf("send a heartbeat to the pull's inbox: %v", err)
	}
	testwait.Eventually(t, "the heartbeat to be queued for the pull", func() bool { return queuedWithStatus(held.replies, pullStatusHeartbeat) })
	ack, err := client.PublishAckWithin(ctx, contracts.Envelope{
		EventID: "evt-queued-settlement", Source: "github", SourceEventID: "queued-settlement",
		Topic: subject, DedupeKey: "github.queued-settlement", IssuedAt: 1,
		PayloadSummary: "checks settled", Payload: `{"kind":"checks"}`, TraceID: "trace",
	})
	if err != nil {
		t.Fatalf("publish the settlement: %v", err)
	}
	testwait.Eventually(t, "the settlement to be queued for the pull behind the heartbeat", func() bool { return queuedWithStatus(held.replies, "") })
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
