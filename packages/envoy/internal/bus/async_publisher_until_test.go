package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAsyncCompletionKeepsTheExpiryArmedBeforeItIsCalled(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	start := time.Now()
	product := clocktest.New(start)
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t,
		WithFallbackWaitUntil(clock.DeadlineAt(time.Time{}, false)),
		WithPublishAcknowledgementClock(product))...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Release)
	const subject = DispatchTopicPrefix + "issue.async-closure.message.created"
	held := hold.Hold(subject)
	w := &window{client: client}
	complete, err := w.send(subject, contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "closure"}, "closure")
	if err != nil {
		t.Fatalf("send before invoking the completion: %v", err)
	}
	testwait.Receive(t, "the completion probe's acknowledgement to be withheld", held.Withheld())
	productEnd := start.Add(5 * time.Second)
	product.AwaitArmedAt(t, "the product expiry before completion is called", productEnd)
	product.Set(productEnd)
	product.Set(productEnd.Add(time.Second))
	answered := make(chan error, 1)
	go func() { answered <- complete() }()
	if err := testwait.Receive(t, "the completion's already-established acknowledgement expiry", answered); !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) {
		t.Fatalf("late completion answered %v, want the already-established acknowledgement expiry", err)
	}
	client.mu.Lock()
	publisher := client.publisher
	client.mu.Unlock()
	if pending := publisher.js.PublishAsyncPending(); pending != 1 {
		t.Fatalf("message expiry left %d native futures, want its one pending future retained until teardown", pending)
	}
	client.Close()
	if pending := publisher.js.PublishAsyncPending(); pending != 0 {
		t.Fatalf("teardown left %d private native futures, want none", pending)
	}
}

func TestAnExpiredAsyncPublishStartsNoNativeSend(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		wire := newUntilWire(t)
		giveUp := time.Now().Add(300 * time.Millisecond)
		client := wire.Client(t, WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)))
		ended, cancel := context.WithDeadline(testwait.Context(t), giveUp)
		defer cancel()
		testwait.Receive(t, "the constructed acknowledgement end before invoking the publish", ended.Done())
		const subject = DispatchTopicPrefix + "issue.async-expired.message.created"
		answer := client.WindowUntil(nil).PublishAsync(contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "expired"})
		if err := testwait.Receive(t, "the expired publish's refusal", answer); !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) {
			t.Fatalf("expired publish answered %v, want acknowledgement expiry before native entry", err)
		}
		if sends := wire.Sent(subject); sends != 0 {
			t.Fatalf("expired publish sent %d native messages, want none", sends)
		}
	})
}

func TestAnAsyncCapacityWaitEndsAtGiveUpAndTeardown(t *testing.T) {
	t.Parallel()
	for _, bounded := range []bool{true, false} {
		name := "teardown"
		if bounded {
			name = "wall give-up"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				wire := newUntilWire(t)
				giveUp := time.Now().Add(2 * time.Second)
				client := wire.Client(t, WithFallbackWaitUntil(clock.DeadlineAt(giveUp, bounded)))
				client.mu.Lock()
				publisher := client.publisher
				client.mu.Unlock()
				defer func() { <-publisher.retire() }()
				const subject = cievidence.CopiesSubjectPrefix + "async-capacity"
				wire.Hold(subject)
				ctx := testwait.Context(t)
				admission := &window{client: client}
				for range asyncPublisherCapacity {
					future, err := publisher.publish(ctx, &nats.Msg{Subject: subject}, admission)
					if err != nil {
						t.Fatalf("fill the native pending capacity: %v", err)
					}
					go publisher.release(future, false)
				}
				wire.AwaitSent(t, subject, asyncPublisherCapacity)
				if pending := publisher.js.PublishAsyncPending(); pending != asyncPublisherCapacity {
					t.Fatalf("the private publisher holds %d futures, want the native capacity %d", pending, asyncPublisherCapacity)
				}
				w := &window{client: client}
				if err := w.pin(publishAcknowledgementTimeout); err != nil {
					t.Fatalf("pin the capacity probe's connection: %v", err)
				}
				type completion struct {
					err error
					at  time.Time
				}
				answer := make(chan completion, 1)
				go func() {
					complete, err := w.sendJetStream(&nats.Msg{Subject: subject})
					if err == nil {
						err = complete()
					}
					answer <- completion{err: err, at: time.Now()}
				}()
				if !bounded {
					client.Close()
				}
				got := testwait.Receive(t, "the full-capacity wait to end while all native slots remain occupied", answer)
				if errors.Is(got.err, nats.ErrJetStreamPublisherClosed) {
					t.Fatalf("the full-capacity publish leaked publisher cleanup: %v", got.err)
				}
				if bounded {
					if !errors.Is(got.err, ErrNotAcknowledged) || !errors.Is(got.err, nats.ErrAsyncPublishTimeout) || errors.Is(got.err, ErrUnavailable) || !got.at.Equal(giveUp) {
						t.Fatalf("the full-capacity publish answered %v at %s, want acknowledgement expiry at %s", got.err, got.at, giveUp)
					}
				} else if !errors.Is(got.err, ErrUnavailable) || errors.Is(got.err, ErrNotAcknowledged) {
					t.Fatalf("the full-capacity publish on the closed client answered %v, want ErrUnavailable", got.err)
				}
				if sent := wire.Sent(subject); sent != asyncPublisherCapacity {
					t.Fatalf("the capacity wait sent %d messages, want only the %d occupying native slots", sent, asyncPublisherCapacity)
				}
				client.Close()
				if pending := publisher.js.PublishAsyncPending(); pending != 0 {
					t.Fatalf("private publisher teardown left %d pending futures", pending)
				}
			})
		})
	}
}

func TestAnExplicitAsyncAcknowledgementSpanOverridesFallbackUntilCleared(t *testing.T) {
	t.Parallel()
	const (
		deliveredSubject = DispatchTopicPrefix + "issue.async-explicit-delivered.message.created"
		withheldSubject  = DispatchTopicPrefix + "issue.async-explicit-withheld.message.created"
	)
	for _, row := range []struct {
		name          string
		clear         bool
		productWait   time.Duration
		publicPending int
	}{
		{name: "explicit span", productWait: 11 * time.Second, publicPending: 2},
		{name: "zero restores fallback", clear: true, productWait: 5 * time.Second, publicPending: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				wire := newUntilWire(t)
				start := time.Now()
				giveUp := start.Add(2 * time.Second)
				product := clocktest.New(start)
				options := []ConnectOption{
					WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)),
					WithPublishAcknowledgementClock(product),
					WithPublishAcknowledgementWait(11 * time.Second),
				}
				if row.clear {
					options = append(options, WithPublishAcknowledgementWait(0))
				}
				client := wire.Client(t, options...)
				window := client.WindowUntil(nil)
				var delivered <-chan error
				var deliveredAck *untilReply
				withheldEnd := start.Add(row.productWait)
				if !row.clear {
					deliveredAck = wire.Hold(deliveredSubject)
					delivered = window.PublishAsync(contracts.Envelope{Topic: deliveredSubject, Source: "dispatch", EventID: "explicit-delivered"})
					testwait.Receive(t, "the first explicit-span acknowledgement to be held for release after G", deliveredAck.Withheld())
					product.AwaitArmedAt(t, "the delivered publish's explicit acknowledgement span", start.Add(row.productWait))
					product.Set(start.Add(time.Second))
					withheldEnd = start.Add(time.Second + row.productWait)
				}
				held := wire.Hold(withheldSubject)
				type completion struct {
					err error
					at  time.Time
				}
				withheld := make(chan completion, 1)
				go func() {
					err := <-window.PublishAsync(contracts.Envelope{Topic: withheldSubject, Source: "dispatch", EventID: "explicit-withheld"})
					withheld <- completion{err: err, at: time.Now()}
				}()
				testwait.Receive(t, "the withheld publish's actual acknowledgement", held.Withheld())
				product.AwaitArmedAt(t, "the selected product acknowledgement span", withheldEnd)
				publicHeld := wire.Hold(withheldSubject)
				public := client.JS()
				future, err := public.PublishAsync(withheldSubject, []byte("public"))
				if err != nil {
					t.Fatalf("publish on the public handle: %v", err)
				}
				t.Cleanup(public.CleanupPublisher)
				testwait.Receive(t, "the public future's acknowledgement to be withheld", publicHeld.Withheld())
				if !row.clear {
					wall, cancel := context.WithDeadline(testwait.Context(t), giveUp)
					defer cancel()
					testwait.Receive(t, "fallback G before releasing the explicit-span acknowledgement", wall.Done())
					deliveredAck.Release()
					if err := testwait.Receive(t, "the explicit-span acknowledgement released after G", delivered); err != nil {
						t.Fatalf("the explicit-span publish released after G answered %v, want success", err)
					}
					select {
					case got := <-withheld:
						t.Fatalf("the withheld explicit-span publish ended before its product clock moved: %v", got.err)
					default:
					}
					product.Set(withheldEnd)
				}
				got := testwait.Receive(t, "the withheld acknowledgement's selected expiry", withheld)
				err = got.err
				if !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, ErrUnavailable) || errors.Is(err, nats.ErrJetStreamPublisherClosed) {
					t.Fatalf("the withheld publish answered %v, want acknowledgement expiry on a current connection", err)
				}
				if row.clear && got.at.Before(giveUp) {
					t.Fatal("the cleared-override publish expired before restored fallback G")
				}
				if pending := public.PublishAsyncPending(); pending != row.publicPending {
					t.Fatalf("message expiry changed public pending futures to %d, want %d retained native futures", pending, row.publicPending)
				}
				select {
				case err := <-future.Err():
					t.Fatalf("another message's expiry cleaned the public future: %v", err)
				case <-future.Ok():
					t.Fatal("the public future was acknowledged despite its held reply")
				default:
				}
				client.Close()
				if pending := public.PublishAsyncPending(); pending != row.publicPending {
					t.Fatalf("client teardown changed public pending futures to %d, want %d", pending, row.publicPending)
				}
				public.CleanupPublisher()
				if err := testwait.Receive(t, "the public handle's own cleanup", future.Err()); !errors.Is(err, nats.ErrJetStreamPublisherClosed) {
					t.Fatalf("the public handle's cleanup answered %v, want ErrJetStreamPublisherClosed", err)
				}
			})
		})
	}
}
