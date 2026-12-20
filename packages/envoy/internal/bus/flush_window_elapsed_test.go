package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A core publish whose flush window was spent before the flush began is answered with the text a
// spent window has always had, which deployed log filters match. The negative control is the same
// publish and flush with time left, which the server confirms.
func TestASpentFlushWindowKeepsItsText(t *testing.T) {
	t.Parallel()
	// The client's windows arm each of their timeouts at the test's give-up, and none under
	// -timeout 0 (clocktest.TimeoutsAtGiveUp), so the pin's wait for a connection ends where the
	// test's own waits do. The flushes the row judges run on no window clock (confirmFlushed).
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithWindowClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const subject = "notifications.team.spent-flush-window"
	w := client.WindowUntil(nil).(*window)
	// The window clock arms this wait at the give-up whatever its span; untilGiveUp's day under
	// -timeout 0 is never armed.
	if err := w.pin(untilGiveUp(t)); err != nil {
		t.Fatalf("pin the window's connection: %v", err)
	}
	flushWithin := func(deadline time.Time) error {
		t.Helper()
		before := observe(w.conn)
		if err := w.conn.Publish(subject, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		// No shared wait: the window under test is deadline, which the control takes from testwait.
		return confirmFlushed(context.Background(), w.conn, subject, before, deadline)
	}
	// No span of its own: the server's answer can come late on a loaded machine with nothing wrong,
	// so the control's window is the test binary's deadline less testwait's margin (30 s).
	if err := flushWithin(time.Now().Add(testwait.Remaining(t, 30*time.Second))); err != nil {
		t.Fatalf("control: a flush with its window to spend answered %v", err)
	}

	// No shared wait: a window already spent, the row's subject.
	spent := flushWithin(time.Now().Add(-time.Second))
	if spent == nil {
		t.Fatal("a flush whose window was spent answered nil")
	}
	if got, want := spent.Error(), errWindowElapsed(subject).Error(); got != want {
		t.Errorf("a spent flush window reads %q, want %q", got, want)
	}
}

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
			// No shared wait: the row asserts the flush's window timeout on the fake.
			return struct{}{}, client.flushWithin(t.Context(), conn, timeout)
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
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithClock(fake))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			const subject = "notifications.team.flush-end"
			held := hold.HoldFlush(subject)
			if err := client.Connection().Publish(subject, nil); err != nil {
				t.Fatal(err)
			}
			// No shared wait: ctx is the caller's end the row asserts, cancelled or timed on the fake.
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
			go func() { answered <- client.flushWithin(ctx, client.Connection(), wait) }()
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
