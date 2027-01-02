package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFlushKeepsItsTimeoutDistinctFromItsCallersEnd(t *testing.T) {
	t.Parallel()
	t.Run("window timeout", func(t *testing.T) {
		t.Parallel()
		proxy := testnats.StartProxy(t, testnats.URL(t))
		start := time.Now()
		fake := clocktest.New(start)
		const timeout = time.Second
		client := serverClient(t, proxy.URL(), WithWindowClock(fake))
		conn := client.Connection()
		if err := conn.Publish("notifications.team.flush-timeout", []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}

		proxy.FreezeServerReplies()
		flushed := runCall(func() (struct{}, error) {
			return struct{}{}, flushWithin(t.Context(), client.ownFlushClock(), conn, timeout)
		})
		t.Cleanup(func() {
			proxy.Restore()
			flushed.await(t, "the flush goroutine to return")
		})

		endsOnlyAt(t, fake, start.Add(timeout), "the flush's window timeout", flushed.done)
		_, err := flushed.await(t, "the flush to end at its window timeout")
		if !errors.Is(err, nats.ErrTimeout) {
			t.Fatalf("the flush answered %v, want %v", err, nats.ErrTimeout)
		}
	})
	for _, ending := range []string{"client timeout", "caller cancel", "caller deadline"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			client, err := ConnectOwningStream([]string{hold.URL()}, WithClock(fake))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			const subject = "notifications.team.flush-end"
			held := hold.HoldFlush(subject)
			if err := client.Connection().Publish(subject, nil); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wait, want := time.Second, nats.ErrTimeout
			at := fake.Now().Add(wait)
			switch ending {
			case "caller cancel":
				want = context.Canceled
			case "caller deadline":
				ctx, cancel = fake.WithTimeout(ctx, wait)
				defer cancel()
				wait, want = time.Hour, context.DeadlineExceeded
			}
			answered := make(chan error, 1)
			go func() { answered <- flushWithin(ctx, client.ownFlushClock(), client.Connection(), wait) }()
			testwait.Receive(t, "the flush's PONG to be withheld", held.Withheld())
			fake.AwaitArmedAt(t, "the flush's or caller's deadline", at)
			select {
			case err := <-answered:
				t.Fatalf("the flush ended before its clock or caller: %v", err)
			default:
			}
			if ending == "caller cancel" {
				cancel()
			} else {
				fake.Set(at)
			}
			err = testwait.Receive(t, "the flush to end at its own or its caller's bound", answered)
			if !errors.Is(err, want) {
				t.Fatalf("the flush answered %v, want %v", err, want)
			}
			if want != nats.ErrTimeout && errors.Is(err, nats.ErrTimeout) {
				t.Fatalf("the caller's end %v also matches nats.ErrTimeout", err)
			}
		})
	}
}

func TestAWordOfTheHubThatCameUnderTheFlushIsGivenThoughTheTimeIsOver(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	type answer struct {
		msg *nats.Msg
		err error
	}
	for name, row := range map[string]struct {
		subject, answer string
		refused         error
	}{
		"an answer": {subject: "test.request.answered", answer: "the answer"},
		"the word that nobody serves the subject": {subject: "test.request.unserved", refused: nats.ErrNoResponders},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other := testnats.Connect(t, url)
			if row.answer != "" {
				if _, err := other.Subscribe(row.subject, func(msg *nats.Msg) { _ = msg.Respond([]byte(row.answer)) }); err != nil {
					t.Fatalf("serve %s: %v", row.subject, err)
				}
			}
			hold := testnats.StartReplyHold(t, url)
			conn := testnats.Connect(t, hold.URL())
			behind, err := conn.SubscribeSync("behind." + row.subject)
			if err != nil {
				t.Fatalf("subscribe to what comes behind the hub's word: %v", err)
			}
			for _, subscribed := range []*nats.Conn{other, conn} {
				if err := subscribed.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("flush a subscription: %v", err)
				}
			}
			flush, passed := hold.HoldFlush(row.subject), hold.WatchReply(row.subject)
			now := clocktest.New(time.Now())
			ctx, end := now.WithTimeout(testwait.Context(t), time.Hour)
			defer end()
			answered := make(chan answer, 1)
			go func() {
				msg, err := RequestConfirmedOnConn(ctx, conn, row.subject, nil)
				answered <- answer{msg, err}
			}()
			testwait.Receive(t, "the hub's word to pass the hold", passed)
			testwait.Receive(t, "the PONG of the request's flush to be withheld", flush.Withheld())
			if err := other.Publish(behind.Subject, nil); err != nil {
				t.Fatalf("publish behind the hub's word: %v", err)
			}
			if _, err := behind.NextMsgWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("UNKNOWN: whether the hub's word is in the inbox: %v", err)
			}

			now.Advance(time.Hour)
			got := testwait.Receive(t, "the end of the request", answered)
			if row.refused != nil {
				if got.msg != nil || !errors.Is(got.err, row.refused) || errors.Is(got.err, ErrUnanswered) {
					t.Errorf("the request says %v, %v, want the hub's word alone: %v", got.msg, got.err, row.refused)
				}
				return
			}
			if got.err != nil || got.msg == nil || string(got.msg.Data) != row.answer {
				t.Errorf("the request says %v, %v, want the answer that lay in its inbox", got.msg, got.err)
			}
		})
	}
}
