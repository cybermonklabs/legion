package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
