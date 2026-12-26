package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStaggeredAsyncPublishesKeepTheirGiveUpAndPublicFutures(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	constructed := time.Now()
	giveUp := constructed.Add(5 * time.Second)
	productStart := time.Now()
	product := clocktest.New(productStart)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.Answered(t,
		bus.WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)),
		bus.WithPublishAcknowledgementClock(product))...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Release)
	window := client.WindowUntil(nil)

	firstHeld := hold.Hold(orderedStreamTopic)
	firstAt := time.Now()
	first := window.PublishAsync(numberedEnvelope(orderedStreamTopic, 1))
	testwait.Receive(t, "the first acknowledgement to be withheld", firstHeld.Withheld())
	product.AwaitArmedAt(t, "the first product acknowledgement bound", productStart.Add(5*time.Second))
	product.Set(productStart.Add(time.Second))

	secondHeld := hold.Hold(orderedStreamTopic)
	secondAt := time.Now()
	second := window.PublishAsync(numberedEnvelope(orderedStreamTopic, 2))
	testwait.Receive(t, "the second acknowledgement to be withheld", secondHeld.Withheld())
	product.AwaitArmedAt(t, "the second product acknowledgement bound", productStart.Add(6*time.Second))

	publicHeld := hold.Hold(orderedStreamTopic)
	public := client.JS()
	future, err := public.PublishAsync(orderedStreamTopic, []byte("public"))
	if err != nil {
		t.Fatalf("publish on the public handle: %v", err)
	}
	t.Cleanup(public.CleanupPublisher)
	testwait.Receive(t, "the public acknowledgement to be withheld", publicHeld.Withheld())

	product.Set(productStart.Add(5 * time.Second))
	if err := testwait.Receive(t, "the first product acknowledgement timeout", first); !errors.Is(err, bus.ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("the first publish answered %v, want ErrNotAcknowledged wrapping the acknowledgement timeout", err)
	}
	select {
	case err := <-second:
		t.Fatalf("the second publish ended at the first publish's product bound: %v", err)
	default:
	}
	if pending := public.PublishAsyncPending(); pending != 1 {
		t.Fatalf("the public handle owns %d pending futures, want only its own future", pending)
	}
	select {
	case err := <-future.Err():
		t.Fatalf("the public future was cleaned by another message's expiry: %v", err)
	case <-future.Ok():
		t.Fatal("the public future was acknowledged despite its held reply")
	default:
	}

	t.Logf("constructed=%s first=%s second=%s G=%s held=%s", constructed.Format(time.RFC3339Nano), firstAt.Format(time.RFC3339Nano), secondAt.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), orderedStreamTopic)
	observed, cancel := context.WithDeadline(testwait.Context(t), giveUp.Add(time.Second))
	defer cancel()
	select {
	case err = <-second:
	case <-observed.Done():
		t.Fatal("the second withheld acknowledgement did not end at the shared wall give-up while its product clock was held")
	}
	if !errors.Is(err, bus.ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, bus.ErrUnavailable) || errors.Is(err, nats.ErrJetStreamPublisherClosed) {
		t.Fatalf("the second publish answered %v, want the established acknowledgement expiry, not publisher cleanup or connection loss", err)
	}
	if time.Now().Before(giveUp) {
		t.Fatal("the second publish expired before the shared wall give-up")
	}
	if pending := public.PublishAsyncPending(); pending != 1 {
		t.Fatalf("the shared give-up changed public pending futures to %d, want 1", pending)
	}
	client.Close()
	if pending := public.PublishAsyncPending(); pending != 1 {
		t.Fatalf("client teardown cleaned %d public pending futures, want the public handle to retain its one future", pending)
	}
	public.CleanupPublisher()
	if err := testwait.Receive(t, "the public handle's own cleanup", future.Err()); !errors.Is(err, nats.ErrJetStreamPublisherClosed) {
		t.Fatalf("public cleanup answered %v, want ErrJetStreamPublisherClosed", err)
	}
	t.Logf("constructed=%s first=%s second=%s G=%s returned=%s", constructed.Format(time.RFC3339Nano), firstAt.Format(time.RFC3339Nano), secondAt.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano))
}
