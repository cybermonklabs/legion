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
	"github.com/sjawhar/envoy/internal/testnats"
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
			server, url := testnats.Start(t)
			hold := testnats.StartReplyHold(t, url)
			constructed := time.Now()
			giveUp := constructed.Add(2 * time.Second)
			options := []ConnectOption{WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true))}
			if row.raw {
				options = append(options, WithPublishAcknowledgementClock(clocktest.New(constructed)))
			} else if !row.core {
				options = append(options, WithPublishAcknowledgementWait(11*time.Second), WithPublishAcknowledgementWait(0))
			}
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, options...)...)
			if err != nil {
				t.Fatalf("connect the synchronous publisher: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(hold.Release)
			const subject = DispatchTopicPrefix + "issue.sync-until.message.created"
			var withheld <-chan struct{}
			if row.core {
				withheld = hold.HoldFlush(subject).Withheld()
			} else {
				withheld = hold.Hold(subject).Withheld()
			}
			delayed, releaseDelay := context.WithDeadline(testwait.Context(t), constructed.Add(1200*time.Millisecond))
			defer releaseDelay()
			<-delayed.Done()
			invoked := time.Now()
			answered := make(chan error, 1)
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
				answered <- err
			}()
			testwait.Receive(t, "the synchronous publish's actual reply or flush to be withheld", withheld)
			heldAt := time.Now()
			observed, cancel := context.WithDeadline(testwait.Context(t), giveUp.Add(time.Second))
			defer cancel()
			select {
			case err := <-answered:
				returned := time.Now()
				t.Logf("constructed=%s invoked=%s G=%s held=%s returned=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
				expired := errors.Is(err, context.DeadlineExceeded) || row.core && errors.Is(err, nats.ErrTimeout)
				if !expired || errors.Is(err, ErrRequestLostWithConnection) || !row.core && !errors.Is(err, ErrUnacknowledged) {
					t.Fatalf("the withheld synchronous publish answered %v, want its retained wall deadline and the stored path's ambiguous acknowledgement", err)
				}
				if returned.Before(giveUp) {
					t.Fatal("the withheld synchronous publish ended before its retained fallback end")
				}
			case <-observed.Done():
				t.Fatal("the withheld synchronous publish did not end at its retained fallback end")
			}
			hold.Release()
			item := contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-expired"}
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
			barrier, err := client.Connection().RequestWithContext(testnats.Context(t), subject+".barrier", []byte(`{"barrier":true}`))
			if err != nil {
				t.Fatalf("publish the stored barrier after the expired publish: %v", err)
			}
			if ack, ok := readPublishAcknowledgement(barrier.Data); !ok || ack.Error != nil || ack.Stream != Stream || ack.Seq != 2 {
				t.Fatalf("the post-expired stored barrier answered %q, want the stream's second stored message", barrier.Data)
			}
			if stored := server.StoredOn(t, testwait.Context(t), Stream, subject); stored != 1 {
				t.Fatalf("the stream holds %d messages after an expired publish, want only the first held publish", stored)
			}
			client.Close()
		})
	}
}

func TestASynchronousPublishAcceptsAnAcknowledgementAfterTheOldChildWait(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	constructed := time.Now()
	giveUp := constructed.Add(10 * time.Second)
	client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t,
		WithFallbackWaitUntil(clock.DeadlineAt(giveUp, true)))...)
	if err != nil {
		t.Fatalf("connect the retained publisher: %v", err)
	}
	t.Cleanup(client.Close)
	held := proxy.WithholdPublishAck(Stream, 1)
	t.Cleanup(held.Release)
	delayed, releaseDelay := context.WithDeadline(testwait.Context(t), constructed.Add(250*time.Millisecond))
	defer releaseDelay()
	<-delayed.Done()
	const subject = DispatchTopicPrefix + "issue.sync-delayed.message.created"
	invoked := time.Now()
	answered := make(chan error, 1)
	go func() {
		answered <- client.Publish(contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-delayed"})
	}()
	testwait.Receive(t, "the real stored acknowledgement to be held before delayed release", held.Held())
	heldAt := time.Now()
	releaseAt, cancelRelease := context.WithDeadline(testwait.Context(t), invoked.Add(5100*time.Millisecond))
	defer cancelRelease()
	<-releaseAt.Done()
	held.Release()
	err = testwait.Receive(t, "the retained Publish to accept its delayed real acknowledgement", answered)
	returned := time.Now()
	t.Logf("constructed=%s invoked=%s G=%s held=%s released=%s returned=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), giveUp.Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano), invoked.Add(5100*time.Millisecond).Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("Publish rejected its real acknowledgement released after the old five-second child: %v", err)
	}
	if returned.Before(invoked.Add(5*time.Second)) || !returned.Before(giveUp) {
		t.Fatal("the delayed publish did not complete after its old child and before retained G")
	}
	if stored := server.StoredOn(t, testwait.Context(t), Stream, subject); stored != 1 {
		t.Fatalf("the delayed publish stored %d messages, want one without an ambiguous-write retry", stored)
	}
	client.Close()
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
			_, url := testnats.Start(t)
			hold := testnats.StartReplyHold(t, url)
			start := time.Now()
			publishClock := clocktest.New(start)
			ackClock := clocktest.New(start)
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t,
				WithFallbackWaitUntil(clock.DeadlineAt(time.Time{}, false)),
				WithPublishAcknowledgementClock(ackClock),
				WithPublishAcknowledgementWait(11*time.Second))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(hold.Release)
			client.publishBoundClock = publishClock
			const subject = DispatchTopicPrefix + "issue.sync-family.message.created"
			var withheld <-chan struct{}
			if row.name == "core confirmation" {
				withheld = hold.HoldFlush(subject).Withheld()
			} else {
				withheld = hold.Hold(subject).Withheld()
			}
			answered := make(chan error, 1)
			go func() {
				answered <- row.publish(client, contracts.Envelope{Topic: subject, Source: "dispatch", EventID: "sync-family"})
			}()
			testwait.Receive(t, "the cross-family publish's actual acknowledgement or flush to be held", withheld)
			publishEnd := start.Add(5 * time.Second)
			if armed := publishClock.Armed(); !slices.ContainsFunc(armed, publishEnd.Equal) {
				t.Fatalf("the independent outer publish clock armed %v, want its unchanged five-second bound", armed)
			}
			if row.name != "core confirmation" {
				ackEnd := start.Add(11 * time.Second)
				if armed := ackClock.Armed(); !slices.ContainsFunc(armed, ackEnd.Equal) {
					t.Fatalf("the stored acknowledgement clock armed %v, want the explicit eleven-second acknowledgement span", armed)
				}
			}
			if err := endsOnlyAt(t, publishClock, publishEnd, "the independent outer publish bound", answered); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the independent outer bound answered %v, want its product-clock deadline", err)
			}
			hold.Release()
			client.Close()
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
			_, url := testnats.Start(t)
			hold := testnats.StartReplyHold(t, url)
			constructed := time.Now()
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t,
				WithFallbackWaitUntil(clock.DeadlineAt(time.Time{}, false)))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(hold.Release)
			const subject = DispatchTopicPrefix + "issue.sync-unbounded.message.created"
			var withheld <-chan struct{}
			if core {
				withheld = hold.HoldFlush(subject).Withheld()
			} else {
				withheld = hold.Hold(subject).Withheld()
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			invoked := time.Now()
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
			testwait.Receive(t, "the unbounded synchronous publish's actual reply or flush to be held", withheld)
			heldAt := time.Now()
			pastOld, releasePastOld := context.WithDeadline(testwait.Context(t), invoked.Add(5100*time.Millisecond))
			defer releasePastOld()
			<-pastOld.Done()
			requireNothingYet(t, answered, "the unbounded publish before its caller cancels")
			cancel()
			err = testwait.Receive(t, "the unbounded synchronous publish to preserve earlier caller cancellation", answered)
			if !errors.Is(err, context.Canceled) || !core && !errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("the canceled unbounded publish answered %v, want caller cancellation with the stored acknowledgement's ambiguity", err)
			}
			t.Logf("constructed=%s invoked=%s G=unbounded held=%s returned=%s caller-canceled=true", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano))
			hold.Release()
			client.Close()
		})
	}
}
