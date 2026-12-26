package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOwnerlessLegacyCallEndsAtItsRetainedWallDeadline(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	conn := testnats.Connect(t, hold.URL())
	constructed := time.Now()
	end := constructed.Add(300 * time.Millisecond)
	js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	held := hold.Hold(jsAPI("STREAM.INFO", "absolute_legacy"))
	invoked := time.Now()
	answer := runCall(func() (*nats.StreamInfo, error) { return js.StreamInfo("absolute_legacy") })
	testwait.Receive(t, "the ownerless stream lookup's reply to be withheld", held.Withheld())
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), jsAPI("STREAM.INFO", "absolute_legacy"))
	observed, cancel := context.WithDeadline(testwait.Context(t), end.Add(time.Second))
	defer cancel()
	select {
	case <-answer.done:
		if !errors.Is(answer.err, context.DeadlineExceeded) {
			t.Fatalf("the withheld ownerless lookup answered %v, want context.DeadlineExceeded at its retained wall end", answer.err)
		}
		if time.Now().Before(end) {
			t.Fatal("the withheld ownerless lookup ended before its retained wall end")
		}
	case <-observed.Done():
		t.Fatal("the ownerless legacy StreamInfo call did not end at its retained wall deadline while its reply was withheld")
	}
}

func TestAnExpiredLegacyWallEndStartsNoNativeRequest(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, url, jsAPI("STREAM.INFO", "expired_legacy"))
	conn := testnats.Connect(t, relay.URL())
	relay.Arm(0)
	js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(time.Now().Add(-time.Second), true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo("expired_legacy"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an expired legacy call answered %v, want context.DeadlineExceeded", err)
	}
	raw, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.StreamInfo("expired_legacy"); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the counting control answered %v, want nats.ErrStreamNotFound", err)
	}
	if got := relay.Sent(); got != 1 {
		t.Fatalf("native requests = %d, want only the counting control", got)
	}
}

func TestDirectLegacySetupDisposesASubscriptionThatAnswersAfterItsWallEnd(t *testing.T) {
	t.Parallel()
	for _, pull := range []bool{false, true} {
		t.Run(fmt.Sprintf("pull=%t", pull), func(t *testing.T) {
			t.Parallel()
			const stream, subject, consumer = "late_setup", "late.setup", "late_consumer"
			_, url := testnats.Start(t)
			seed := testnats.Connect(t, url)
			raw, err := seed.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			deleted, err := seed.SubscribeSync(jsAPI("CONSUMER.DELETE", stream, consumer))
			if err != nil {
				t.Fatal(err)
			}
			if err := seed.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			create := jsAPI("CONSUMER.CREATE", stream, consumer, subject)
			relay := testnats.StartUnansweredRelayOn(t, url, create)
			conn := testnats.Connect(t, relay.URL())
			released := make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			t.Cleanup(release)
			relay.HoldNext(released)
			constructed := time.Now()
			end := constructed.Add(300 * time.Millisecond)
			js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			invoked := time.Now()
			life := testwait.Context(t)
			setup := runCall(func() (*nats.Subscription, error) {
				opts := []nats.SubOpt{nats.BindStream(stream), nats.SkipConsumerLookup(), nats.Context(life)}
				if pull {
					return js.PullSubscribe(subject, consumer, opts...)
				}
				return js.Subscribe(subject, func(*nats.Msg) {}, append(opts, nats.Durable(consumer))...)
			})
			awaitSent(t, relay, 1, "the direct setup's outgoing consumer create to be held")
			t.Logf("constructed=%s invoked=%s give-up=%s held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), create)
			sub, err := setup.await(t, "the direct setup to end while the consumer create remains held")
			if sub != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the abandoned setup answered sub=%v error=%v, want nil and context.DeadlineExceeded", sub, err)
			}
			release()
			if _, err := deleted.NextMsgWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("the successful late subscription was not unsubscribed: %v", err)
			}
		})
	}
}

func TestSuccessfulDirectLegacySetupKeepsItsSubscriptionLifetime(t *testing.T) {
	t.Parallel()
	for _, pull := range []bool{false, true} {
		t.Run(fmt.Sprintf("pull=%t", pull), func(t *testing.T) {
			t.Parallel()
			const stream, subject = "live_setup", "live.setup"
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			raw, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			js, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
			if err != nil {
				t.Fatal(err)
			}
			delivered := make(chan string, 1)
			var sub *nats.Subscription
			if pull {
				sub, err = js.PullSubscribe(subject, "", nats.BindStream(stream), nats.Context(testwait.Context(t)))
			} else {
				sub, err = js.Subscribe(subject, func(msg *nats.Msg) { delivered <- string(msg.Data) }, nats.BindStream(stream), nats.Context(testwait.Context(t)))
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if _, err := raw.Publish(subject, []byte("after setup")); err != nil {
				t.Fatal(err)
			}
			if pull {
				messages, err := sub.Fetch(1, nats.Context(testnats.Context(t)))
				if err != nil || len(messages) != 1 || string(messages[0].Data) != "after setup" {
					t.Fatalf("the successful pull setup lost its lifetime: messages=%v error=%v", messages, err)
				}
			} else if got := testwait.Receive(t, "a message after the temporary setup guard ended", delivered); got != "after setup" {
				t.Fatalf("the subscription delivered %q, want after setup", got)
			}
		})
	}
}

func TestLaterConsumerNamesPagesKeepTheExplicitOwnersWallEnd(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	conn := testnats.Connect(t, hold.URL())
	raw, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"page.probe"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	constructed := time.Now()
	end := constructed.Add(500 * time.Millisecond)
	owner := &Client{clock: clock.Real(), fallbackWaitUntil: clock.DeadlineAt(end, true)}
	pages := consumerNamesOn(owner, conn)
	if _, err := pages(testwait.Context(t), 0); err != nil {
		t.Fatal(err)
	}
	held := hold.Hold(StreamConsumerNamesSubject)
	invoked := time.Now()
	second := runCall(func() (consumerNamesPage, error) { return pages(context.Background(), 1) })
	testwait.Receive(t, "the later consumer-name page's reply to be withheld", held.Withheld())
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s offset=1 owner-not-registered=true", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), StreamConsumerNamesSubject)
	_, err = second.await(t, "the later page to end at the same wall deadline")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the later page answered %v, want context.DeadlineExceeded", err)
	}
}

func TestALegacyWallEndAllowsAnAnswerAfterTheOldNativeChildWait(t *testing.T) {
	t.Parallel()
	const stream, subject = "late_answer", "late.answer"
	_, url := testnats.Start(t)
	seed := testnats.Connect(t, url)
	raw, err := seed.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, jsAPI("STREAM.INFO", stream))
	conn := testnats.Connect(t, relay.URL())
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	relay.HoldNext(released)
	constructed := time.Now()
	end := constructed.Add(8 * time.Second)
	js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true))
	if err != nil {
		t.Fatal(err)
	}
	invoked := time.Now()
	read := runCall(func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
	awaitSent(t, relay, 1, "the stream lookup to be held before the native five-second child wait")
	timer := time.AfterFunc(time.Until(invoked.Add(5100*time.Millisecond)), release)
	defer timer.Stop()
	info, err := read.await(t, "the stream lookup to accept its answer after the old native child wait")
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s released-after=5.1s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), relay.Subject())
	if err != nil || info == nil || info.Config.Name != stream {
		t.Fatalf("the answer after the old native child wait was rejected: info=%v error=%v", info, err)
	}
}

func TestALegacyWallEndPreservesStreamInfoOptionsAndCallerRequest(t *testing.T) {
	t.Parallel()
	const stream, subject = "request_options", "options.match"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	raw, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Publish(subject, []byte("stored")); err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 8)
	js, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t), nats.APIPrefix("$JS.API"), nats.ClientTrace{
		RequestSent: func(subject string, _ []byte) {
			select {
			case sent <- subject:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := &nats.StreamInfoRequest{SubjectsFilter: subject}
	info, err := js.StreamInfo(stream, request, nats.MaxWait(time.Hour))
	if err != nil {
		t.Fatalf("the explicit wait/options collided with the effective context: %v", err)
	}
	if info.State.Subjects[subject] != 1 || request.SubjectsFilter != subject {
		t.Fatalf("stream info/options changed: subjects=%v request=%+v", info.State.Subjects, request)
	}
	if got := testwait.Receive(t, "the retained handle's native trace", sent); got != jsAPI("STREAM.INFO", stream) {
		t.Fatalf("API prefix/trace used %q, want the stream-info request", got)
	}
}
