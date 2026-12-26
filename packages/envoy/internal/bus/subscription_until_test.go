package bus

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type observedSubscriptionBind struct {
	nats.JetStreamContext
	finished chan *nats.Subscription
}

func (js observedSubscriptionBind) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	sub, err := js.JetStreamContext.Subscribe(subject, handler, opts...)
	js.finished <- sub
	return sub, err
}

func TestAnAbandonedSubscriptionBindCannotSettleANewerAttempt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	hold := testnats.StartReplyHold(t, uri)
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1),
		WithClock(clocktest.Held()), WithFallbackWaitUntil(clock.DeadlineAt(testwait.GiveUpAt(t))),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Release)
	admin := testnats.Connect(t, uri)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream handle: %v", err)
	}
	const consumer, subject = "abandoned-bind-until", "notifications.github.test.abandoned-bind-until"
	info, err := js.AddConsumer(Stream, &nats.ConsumerConfig{
		Durable: consumer, DeliverSubject: nats.NewInbox(), AckPolicy: nats.AckExplicitPolicy,
		FilterSubject: subject,
	}, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	lookup := "$JS.API.CONSUMER.INFO." + Stream + "." + consumer
	requests, err := admin.SubscribeSync(lookup)
	if err != nil {
		t.Fatalf("observe the durable lookup: %v", err)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the lookup observer: %v", err)
	}
	native, err := client.Connection().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the recoverable bind's native handle: %v", err)
	}
	finished := make(chan *nats.Subscription, 2)
	client.mu.Lock()
	client.js = observedSubscriptionBind{JetStreamContext: native, finished: finished}
	client.mu.Unlock()
	type answer struct {
		sub *nats.Subscription
		err error
	}
	oldLifetime, cancelOld := context.WithCancel(testwait.Context(t))
	defer cancelOld()
	oldAnswer := make(chan answer, 1)
	heldOld := hold.Hold(lookup)
	go func() {
		sub, err := client.Subscribe(subject, func(*nats.Msg) {}, nats.Bind(Stream, consumer), nats.Context(oldLifetime))
		oldAnswer <- answer{sub, err}
	}()
	oldRequest, err := requests.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("observe the old bind's %s request: %v", lookup, err)
	}
	testwait.Receive(t, "the old bind's consumer-info reply to be withheld", heldOld.Withheld())
	waitingLifetime, cancelWaiting := context.WithCancel(testwait.Context(t))
	waitingAnswer := make(chan answer, 1)
	go func() {
		sub, err := client.Subscribe(subject, func(*nats.Msg) {}, nats.Bind(Stream, consumer), nats.Context(waitingLifetime))
		waitingAnswer <- answer{sub, err}
	}()
	cancelWaiting()
	waiting := testwait.Receive(t, "a Subscribe waiting for the older binding slot to observe its caller cancellation", waitingAnswer)
	if waiting.sub != nil || !errors.Is(waiting.err, context.Canceled) {
		t.Fatalf("the waiting bind returned (%v, %v), want nil and context.Canceled", waiting.sub, waiting.err)
	}
	cancelOld()
	old := testwait.Receive(t, "the abandoned public Subscribe to return while its native lookup is held", oldAnswer)
	if old.sub != nil || !errors.Is(old.err, context.Canceled) {
		t.Fatalf("the abandoned bind returned (%v, %v), want nil and context.Canceled", old.sub, old.err)
	}

	hold.Release()
	heldNew := hold.Hold(lookup)
	newAnswer := make(chan answer, 1)
	newLifetime, cancelNew := context.WithCancel(testwait.Context(t))
	defer cancelNew()
	go func() {
		sub, err := client.Subscribe(subject, func(*nats.Msg) {}, nats.Bind(Stream, consumer), nats.Context(newLifetime))
		newAnswer <- answer{sub, err}
	}()
	newRequest, err := requests.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("observe the newer bind's %s request: %v", lookup, err)
	}
	testwait.Receive(t, "the newer bind's consumer-info reply to be withheld", heldNew.Withheld())
	client.subscriptionsMu.Lock()
	newSlot := client.subscriptions[jetStreamSubscription].binding
	client.subscriptionsMu.Unlock()
	payload, err := json.Marshal(struct {
		Type string `json:"type"`
		*nats.ConsumerInfo
	}{"io.nats.jetstream.api.v1.consumer_info_response", info})
	if err != nil {
		t.Fatalf("encode the held consumer info: %v", err)
	}
	if err := admin.Publish(oldRequest.Reply, payload); err != nil {
		t.Fatalf("answer only the abandoned native lookup: %v", err)
	}
	late := testwait.Receive(t, "the abandoned native Subscribe to finish", finished)
	if late != nil {
		testwait.Until(t, "the late subscription to be disposed", func() (bool, bool) {
			valid := late.IsValid()
			return valid, !valid
		})
	}
	client.subscriptionsMu.Lock()
	current := client.subscriptions[jetStreamSubscription]
	client.subscriptionsMu.Unlock()
	if current.binding != newSlot || current.active != nil || current.subscribed != nil {
		t.Fatalf("the late bind changed the newer slot: binding %p (want %p), active %p, subscribed %p", current.binding, newSlot, current.active, current.subscribed)
	}
	select {
	case <-newSlot:
		t.Fatal("the abandoned bind closed the newer attempt's binding channel")
	default:
	}
	select {
	case got := <-newAnswer:
		t.Fatalf("the newer bind returned before its own reply: (%v, %v)", got.sub, got.err)
	default:
	}

	hold.Release()
	if err := admin.Publish(newRequest.Reply, payload); err != nil {
		t.Fatalf("answer the newer native lookup: %v", err)
	}
	newer := testwait.Receive(t, "the newer public Subscribe to return its own subscription", newAnswer)
	if newer.err != nil || newer.sub == nil || !newer.sub.IsValid() {
		t.Fatalf("the newer bind returned (%v, %v), want a live subscription", newer.sub, newer.err)
	}
	if !client.SubOK() {
		t.Fatal("the successful subscription did not survive setup completion")
	}
	client.subscriptionsMu.Lock()
	current = client.subscriptions[jetStreamSubscription]
	client.subscriptionsMu.Unlock()
	if current.binding != nil || current.active != newer.sub || current.subscribed != newer.sub {
		t.Fatalf("the settled registration holds binding %p, active %p, subscribed %p; want no binding and the newer subscription %p", current.binding, current.active, current.subscribed, newer.sub)
	}
	cancelNew()
	testwait.Until(t, "the successful subscription's original lifetime cancellation to stop it", func() (bool, bool) {
		valid := newer.sub.IsValid()
		return valid, !valid
	})
}
