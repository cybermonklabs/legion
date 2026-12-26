package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStaggeredAsyncPublishesKeepTheirGiveUpAndPublicFutures(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		wire := newUntilWire(t)
		start := time.Now()
		giveUp := start.Add(5 * time.Second)
		product := clocktest.New(start)
		client := wire.Client(t, WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)), WithPublishAcknowledgementClock(product))
		window := client.WindowUntil(nil)
		const subject = DispatchTopicPrefix + "issue.staggered-until.message.created"
		firstHeld := wire.Hold(subject)
		first := window.PublishAsync(contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "first"})
		testwait.Receive(t, "the first acknowledgement to be withheld", firstHeld.Withheld())
		product.AwaitArmedAt(t, "the first product acknowledgement bound", start.Add(5*time.Second))
		product.Set(start.Add(time.Second))
		secondHeld := wire.Hold(subject)
		type completion struct {
			err error
			at  time.Time
		}
		second := make(chan completion, 1)
		go func() {
			err := <-window.PublishAsync(contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "second"})
			second <- completion{err: err, at: time.Now()}
		}()
		testwait.Receive(t, "the second acknowledgement to be withheld", secondHeld.Withheld())
		product.AwaitArmedAt(t, "the second product acknowledgement bound", start.Add(6*time.Second))
		publicHeld := wire.Hold(subject)
		public := client.JS()
		future, err := public.PublishAsync(subject, []byte("public"))
		if err != nil {
			t.Fatalf("publish on the public handle: %v", err)
		}
		t.Cleanup(public.CleanupPublisher)
		testwait.Receive(t, "the public acknowledgement to be withheld", publicHeld.Withheld())
		product.Set(start.Add(5 * time.Second))
		if err := testwait.Receive(t, "the first product acknowledgement timeout", first); !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, ErrUnavailable) {
			t.Fatalf("the first publish answered %v, want its product acknowledgement expiry", err)
		}
		select {
		case got := <-second:
			t.Fatalf("the second publish ended at the first publish's product bound: %v", got.err)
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
		got := testwait.Receive(t, "the second withheld acknowledgement to end at G while its product clock is held", second)
		if !errors.Is(got.err, ErrNotAcknowledged) || !errors.Is(got.err, nats.ErrAsyncPublishTimeout) || errors.Is(got.err, ErrUnavailable) || errors.Is(got.err, nats.ErrJetStreamPublisherClosed) || !got.at.Equal(giveUp) {
			t.Fatalf("the second publish answered %v at %s, want acknowledgement expiry at %s", got.err, got.at, giveUp)
		}
		if pending := public.PublishAsyncPending(); pending != 1 {
			t.Fatalf("the shared give-up changed public pending futures to %d, want 1", pending)
		}
		client.Close()
		if pending := public.PublishAsyncPending(); pending != 1 {
			t.Fatalf("client teardown cleaned %d public pending futures, want one", pending)
		}
		public.CleanupPublisher()
		if err := testwait.Receive(t, "the public handle's own cleanup", future.Err()); !errors.Is(err, nats.ErrJetStreamPublisherClosed) {
			t.Fatalf("public cleanup answered %v, want ErrJetStreamPublisherClosed", err)
		}
	})
}
