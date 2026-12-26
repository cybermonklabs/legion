package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASynchronousPublishKeepsItsRetainedFallbackEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		core bool
		raw  bool
	}{
		{name: "raw stored acknowledgement", raw: true},
		{name: "contextual stored acknowledgement"},
		{name: "core confirmation", core: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				wire := newUntilWire(t)
				constructed := time.Now()
				giveUp := constructed.Add(2 * time.Second)
				options := []ConnectOption{WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true))}
				if row.raw {
					options = append(options, WithPublishAcknowledgementClock(clocktest.New(constructed)))
				} else if !row.core {
					options = append(options, WithPublishAcknowledgementWait(11*time.Second), WithPublishAcknowledgementWait(0))
				}
				client := wire.Client(t, options...)
				const subject = DispatchTopicPrefix + "issue.sync-until.message.created"
				held := wire.Hold(subject)
				held.flush = row.core
				delayed, releaseDelay := context.WithDeadline(testwait.Context(t), constructed.Add(1200*time.Millisecond))
				defer releaseDelay()
				testwait.Receive(t, "the later invocation of the already-constructed fallback policy", delayed.Done())
				type completion struct {
					err error
					at  time.Time
				}
				answered := make(chan completion, 1)
				ctx := testwait.Context(t)
				go func() {
					item := contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-until"}
					var err error
					switch {
					case row.core:
						err = client.PublishCoreContext(ctx, subject, item)
					case row.raw:
						_, err = client.PublishRetained(ctx, subject, []byte(`{"sync":true}`), "sync-until")
					default:
						_, err = client.PublishStoredAck(ctx, subject, item, "sync-until")
					}
					answered <- completion{err: err, at: time.Now()}
				}()
				testwait.Receive(t, "the synchronous publish's actual reply or flush to be withheld", held.Withheld())
				got := testwait.Receive(t, "the withheld synchronous publish to end at its retained fallback", answered)
				expired := errors.Is(got.err, context.DeadlineExceeded) || row.core && errors.Is(got.err, nats.ErrTimeout)
				if !expired || errors.Is(got.err, ErrRequestLostWithConnection) || !row.core && !errors.Is(got.err, ErrUnacknowledged) || !got.at.Equal(giveUp) {
					t.Fatalf("the withheld synchronous publish answered %v at %s, want retained deadline at %s with the stored path's ambiguity", got.err, got.at, giveUp)
				}
				held.Release()
				item := contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-expired"}
				var err error
				switch {
				case row.core:
					err = client.PublishCoreContext(ctx, subject, item)
				case row.raw:
					_, err = client.PublishRetained(ctx, subject, []byte(`{"expired":true}`), "sync-expired")
				default:
					_, err = client.PublishStoredAck(ctx, subject, item, "sync-expired")
				}
				if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnacknowledged) {
					t.Fatalf("the publish invoked after fallback G answered %v, want an unsent deadline error", err)
				}
				barrier, err := client.Connection().RequestWithContext(testwait.Context(t), subject+".barrier", []byte(`{"barrier":true}`))
				if err != nil {
					t.Fatalf("publish the stored barrier after the expired publish: %v", err)
				}
				if ack, ok := readPublishAcknowledgement(barrier.Data); !ok || ack.Error != nil || ack.Stream != Stream || ack.Seq != 2 {
					t.Fatalf("the post-expired stored barrier answered %q, want the stream's second stored message", barrier.Data)
				}
				if stored := wire.StoredOn(t, subject); stored != 1 {
					t.Fatalf("the stream holds %d messages after an expired publish, want only the first held publish", stored)
				}
			})
		})
	}
}

func TestASynchronousPublishAcceptsAnAcknowledgementAfterTheOldChildWait(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		wire := newUntilWire(t)
		constructed := time.Now()
		giveUp := constructed.Add(10 * time.Second)
		client := wire.Client(t, WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)))
		const subject = DispatchTopicPrefix + "issue.sync-delayed.message.created"
		held := wire.Hold(subject)
		delayed, cancelDelay := context.WithDeadline(testwait.Context(t), constructed.Add(250*time.Millisecond))
		defer cancelDelay()
		testwait.Receive(t, "the delayed invocation of the retained publisher", delayed.Done())
		invoked := time.Now()
		type completion struct {
			err error
			at  time.Time
		}
		answered := make(chan completion, 1)
		go func() {
			err := client.Publish(contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-delayed"})
			answered <- completion{err: err, at: time.Now()}
		}()
		testwait.Receive(t, "the real stored acknowledgement before delayed release", held.Withheld())
		releaseAt := invoked.Add(5100 * time.Millisecond)
		timer := time.AfterFunc(time.Until(releaseAt), held.Release)
		defer timer.Stop()
		got := testwait.Receive(t, "the retained Publish to accept its delayed real acknowledgement", answered)
		if got.err != nil || got.at.Before(releaseAt) || !got.at.Before(giveUp) {
			t.Fatalf("the delayed publish answered %v at %s, want success after %s before %s", got.err, got.at, releaseAt, giveUp)
		}
		barrier, err := client.Connection().RequestWithContext(testwait.Context(t), subject+".barrier", nil)
		if err != nil {
			t.Fatal(err)
		}
		if ack, ok := readPublishAcknowledgement(barrier.Data); !ok || ack.Error != nil || ack.Stream != Stream || ack.Seq != 2 {
			t.Fatalf("the delayed publish's stored barrier answered %q, want the second stored message", barrier.Data)
		}
		if stored := wire.StoredOn(t, subject); stored != 1 {
			t.Fatalf("the delayed publish stored %d messages, want one without an ambiguous-write retry", stored)
		}
	})
}

func TestAnAcknowledgementSpanDoesNotChangeTheOuterPublishBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		publish func(*Client, contracts.Envelope) error
	}{
		{name: "outer stored publish", publish: func(client *Client, item contracts.Envelope) error {
			_, err := client.PublishReportingDuplicate(item)
			return err
		}},
		{name: "core confirmation", publish: func(client *Client, item contracts.Envelope) error {
			return client.PublishCoreContext(context.Background(), item.Topic, item)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				wire := newUntilWire(t)
				start := time.Now()
				publishClock := clocktest.New(start)
				ackClock := clocktest.New(start)
				client := wire.Client(t, WithFallbackWaitUntil(clock.DeadlineAt(time.Time{}, false)), WithPublishAcknowledgementClock(ackClock), WithPublishAcknowledgementWait(11*time.Second))
				client.publishBoundClock = publishClock
				const subject = DispatchTopicPrefix + "issue.sync-family.message.created"
				held := wire.Hold(subject)
				held.flush = row.name == "core confirmation"
				answered := make(chan error, 1)
				go func() {
					answered <- row.publish(client, contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-family"})
				}()
				testwait.Receive(t, "the cross-family publish's actual acknowledgement or flush to be held", held.Withheld())
				publishEnd := start.Add(5 * time.Second)
				if armed := publishClock.Armed(); !slices.ContainsFunc(armed, publishEnd.Equal) {
					t.Fatalf("the independent outer publish clock armed %v, want its unchanged five-second bound", armed)
				}
				if row.name != "core confirmation" {
					ackEnd := start.Add(11 * time.Second)
					if armed := ackClock.Armed(); !slices.ContainsFunc(armed, ackEnd.Equal) {
						t.Fatalf("the acknowledgement clock armed %v, want the explicit eleven-second span", armed)
					}
				}
				publishClock.Set(publishEnd.Add(-time.Nanosecond))
				select {
				case err := <-answered:
					t.Fatalf("the outer publish ended before its own clock bound: %v", err)
				default:
				}
				publishClock.Set(publishEnd)
				if err := testwait.Receive(t, "the independent outer publish bound", answered); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the independent outer bound answered %v, want its product-clock deadline", err)
				}
				held.Release()
			})
		})
	}
}

func TestAnUnboundedSynchronousPublishWaitsForEarlierCallerCancellation(t *testing.T) {
	t.Parallel()
	for _, core := range []bool{false, true} {
		name := "stored acknowledgement"
		if core {
			name = "core confirmation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				wire := newUntilWire(t)
				client := wire.Client(t, WithFallbackWaitUntil(clock.DeadlineAt(time.Time{}, false)))
				const subject = DispatchTopicPrefix + "issue.sync-unbounded.message.created"
				held := wire.Hold(subject)
				held.flush = core
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				answered := make(chan error, 1)
				go func() {
					item := contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-unbounded"}
					var err error
					if core {
						err = client.PublishCoreContext(ctx, subject, item)
					} else {
						_, err = client.PublishStoredAck(ctx, subject, item, "sync-unbounded")
					}
					answered <- err
				}()
				testwait.Receive(t, "the unbounded publish's actual reply or flush to be held", held.Withheld())
				testwait.Idle(t, 5100*time.Millisecond, "the unbounded fallback must not install the old five-second publish timer; all native I/O is on in-process pipes inside this bubble")
				select {
				case err := <-answered:
					t.Fatalf("the unbounded publish ended before caller cancellation after the old child timer: %v", err)
				default:
				}
				cancel()
				err := testwait.Receive(t, "the unbounded publish to preserve earlier caller cancellation", answered)
				if !errors.Is(err, context.Canceled) || !core && !errors.Is(err, ErrUnacknowledged) {
					t.Fatalf("the canceled unbounded publish answered %v, want caller cancellation with the stored acknowledgement's ambiguity", err)
				}
				held.Release()
			})
		})
	}
}
