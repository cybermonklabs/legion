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
	invoked := time.Now()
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
	observed, cancel := context.WithTimeout(testwait.Context(t), time.Second)
	defer cancel()
	select {
	case err := <-answered:
		if !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) {
			t.Fatalf("late completion answered %v, want the already-established acknowledgement expiry", err)
		}
	case <-observed.Done():
		t.Fatal("calling completion after its expiry restarted the acknowledgement wait")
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
	t.Logf("constructed=%s invoked=%s G=unbounded product-end=%s held=%s", start.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), productEnd.Format(time.RFC3339Nano), subject)
}

func TestAnExpiredAsyncPublishStartsNoNativeSend(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	const subject = DispatchTopicPrefix + "issue.async-expired.message.created"
	relay := testnats.StartUnansweredRelayOn(t, url, subject)
	constructed := time.Now()
	giveUp := constructed.Add(300 * time.Millisecond)
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)))...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(client.Close)
	ended, cancel := context.WithDeadline(testwait.Context(t), giveUp)
	defer cancel()
	<-ended.Done()
	relay.Arm(0)
	invoked := time.Now()
	answer := client.WindowUntil(nil).PublishAsync(contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "expired"})
	if err := testwait.Receive(t, "the expired publish's refusal", answer); !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) {
		t.Fatalf("expired publish answered %v, want acknowledgement expiry before native entry", err)
	}
	if sends := relay.Sent(); sends != 0 {
		t.Fatalf("expired publish sent %d native messages, want none", sends)
	}
	t.Logf("constructed=%s invoked=%s G=%s held=%s sends=0", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), subject)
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
			_, url := testnats.Start(t)
			const subject = cievidence.CopiesSubjectPrefix + "async-capacity"
			relay := testnats.StartUnansweredRelayOn(t, url, subject)
			constructed := time.Now()
			giveUp := constructed.Add(2 * time.Second)
			client, err := Connect([]string{relay.URL()}, answered(t, WithFallbackWaitUntil(clock.DeadlineAt(giveUp, bounded)))...)
			if err != nil {
				t.Fatalf("connect the publisher: %v", err)
			}
			t.Cleanup(client.Close)
			client.mu.Lock()
			publisher := client.publisher
			client.mu.Unlock()
			defer func() { <-publisher.retire() }()
			relay.Arm(asyncPublisherCapacity)
			ctx := testwait.Context(t)
			for range asyncPublisherCapacity {
				future, err := publisher.publish(ctx, &nats.Msg{Subject: subject})
				if err != nil {
					t.Fatalf("fill the native pending capacity: %v", err)
				}
				go publisher.release(future, false)
			}
			testwait.Until(t, "every capacity-filling publish to reach the relay", func() (int, bool) {
				sent := relay.Sent()
				return sent, sent == asyncPublisherCapacity
			})
			if pending := publisher.js.PublishAsyncPending(); pending != asyncPublisherCapacity {
				t.Fatalf("the private publisher holds %d futures, want the native capacity %d", pending, asyncPublisherCapacity)
			}
			w := &window{client: client}
			if err := w.pin(publishAcknowledgementTimeout); err != nil {
				t.Fatalf("pin the capacity probe's connection: %v", err)
			}
			invoked := time.Now()
			answer := make(chan error, 1)
			go func() {
				complete, err := w.sendJetStream(&nats.Msg{Subject: subject})
				if err == nil {
					err = complete()
				}
				answer <- err
			}()
			if !bounded {
				client.Close()
			}
			observed, cancel := context.WithDeadline(testwait.Context(t), giveUp.Add(time.Second))
			defer cancel()
			select {
			case err := <-answer:
				if errors.Is(err, nats.ErrJetStreamPublisherClosed) {
					t.Fatalf("the full-capacity publish leaked publisher cleanup: %v", err)
				}
				if bounded {
					if !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, ErrUnavailable) {
						t.Fatalf("the full-capacity publish answered %v, want acknowledgement expiry on its current connection", err)
					}
				} else if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotAcknowledged) {
					t.Fatalf("the full-capacity publish on the closed client answered %v, want ErrUnavailable", err)
				}
				if bounded && time.Now().Before(giveUp) {
					t.Fatal("the full-capacity publish ended before its selected wall give-up")
				}
			case <-observed.Done():
				t.Fatal("the full-capacity native-entry wait outlived its give-up or publisher teardown")
			}
			if sent := relay.Sent(); sent != asyncPublisherCapacity {
				t.Fatalf("the capacity wait sent %d messages, want only the %d occupying native slots", sent, asyncPublisherCapacity)
			}
			client.Close()
			if pending := publisher.js.PublishAsyncPending(); pending != 0 {
				t.Fatalf("private publisher teardown left %d pending futures", pending)
			}
			t.Logf("constructed=%s invoked=%s G=%s bounded=%t held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), bounded, subject)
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
			_, url := testnats.Start(t)
			proxy := testnats.StartProxy(t, url)
			hold := testnats.StartReplyHold(t, proxy.URL())
			constructed := time.Now()
			giveUp := constructed.Add(2 * time.Second)
			product := clocktest.New(constructed)
			options := []ConnectOption{
				WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)),
				WithPublishAcknowledgementClock(product),
				WithPublishAcknowledgementWait(11 * time.Second),
			}
			if row.clear {
				options = append(options, WithPublishAcknowledgementWait(0))
			}
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, options...)...)
			if err != nil {
				t.Fatalf("connect the publisher: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(hold.Release)
			window := client.WindowUntil(nil)

			var (
				delivered    <-chan error
				deliveredAck *testnats.Withheld
				withheldEnd  = constructed.Add(row.productWait)
			)
			if !row.clear {
				deliveredAck = proxy.WithholdPublishAck(Stream, 1)
				t.Cleanup(deliveredAck.Release)
				delivered = window.PublishAsync(contracts.Envelope{
					Topic: deliveredSubject, Source: "dispatch", EventID: "explicit-delivered",
				})
				testwait.Receive(t, "the first explicit-span acknowledgement to be held for release after G", deliveredAck.Held())
				product.AwaitArmedAt(t, "the delivered publish's explicit acknowledgement span", constructed.Add(row.productWait))
				product.Set(constructed.Add(time.Second))
				withheldEnd = constructed.Add(time.Second + row.productWait)
			}

			held := hold.Hold(withheldSubject)
			invoked := time.Now()
			withheld := window.PublishAsync(contracts.Envelope{
				Topic: withheldSubject, Source: "dispatch", EventID: "explicit-withheld",
			})
			testwait.Receive(t, "the withheld publish's acknowledgement to be withheld", held.Withheld())
			product.AwaitArmedAt(t, "the selected product acknowledgement span", withheldEnd)

			publicHeld := hold.Hold(withheldSubject)
			public := client.JS()
			future, err := public.PublishAsync(withheldSubject, []byte("public"))
			if err != nil {
				t.Fatalf("publish on the public handle: %v", err)
			}
			t.Cleanup(public.CleanupPublisher)
			testwait.Receive(t, "the public future's acknowledgement to be withheld", publicHeld.Withheld())
			t.Logf("constructed=%s invoked=%s G=%s product-end=%s delivered=%s held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), withheldEnd.Format(time.RFC3339Nano), deliveredSubject, withheldSubject)

			if !row.clear {
				wall, cancelWall := context.WithDeadline(testwait.Context(t), giveUp)
				defer cancelWall()
				<-wall.Done()
				if time.Now().Before(giveUp) {
					t.Fatal("waiting for fallback G ended early")
				}
				deliveredAck.Release()
				if err := testwait.Receive(t, "the explicit-span publish released after fallback G to be acknowledged", delivered); err != nil {
					t.Fatalf("the explicit-span publish released after fallback G answered %v, want acknowledgement", err)
				}
				select {
				case err := <-withheld:
					t.Fatalf("the withheld explicit-span publish ended before its product clock moved: %v", err)
				default:
				}
				product.Set(withheldEnd)
				err := testwait.Receive(t, "the withheld explicit-span publish to expire on its product clock", withheld)
				if !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, ErrUnavailable) || errors.Is(err, nats.ErrJetStreamPublisherClosed) {
					t.Fatalf("the withheld explicit-span publish answered %v, want acknowledgement expiry on a current connection", err)
				}
			} else {
				observed, cancelObserved := context.WithDeadline(testwait.Context(t), giveUp.Add(time.Second))
				defer cancelObserved()
				select {
				case err := <-withheld:
					if !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrAsyncPublishTimeout) || errors.Is(err, ErrUnavailable) || errors.Is(err, nats.ErrJetStreamPublisherClosed) {
						t.Fatalf("the cleared-override publish answered %v, want acknowledgement expiry on a current connection", err)
					}
					if time.Now().Before(giveUp) {
						t.Fatal("the cleared-override publish expired before restored fallback G")
					}
				case <-observed.Done():
					t.Fatal("the cleared-override publish did not end at restored fallback G while its product clock was held")
				}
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
	}
}
