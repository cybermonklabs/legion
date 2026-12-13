package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A core publish whose flush window was spent before the flush began is answered with the text a
// spent window has always had, which deployed log filters match. The negative control is the same
// publish and flush with time left, which the server confirms.
func TestASpentFlushWindowKeepsItsText(t *testing.T) {
	t.Parallel()
	client, err := ConnectLettingRetries(t, ConnectOwningStream, []string{testnats.URL(t)}, answered(t,
		WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))),
		WithWriteDeadline(UntilGiveUp(t)),
		WithWindowClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))),
	)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const subject = "notifications.team.spent-flush-window"
	w := client.WindowUntil(nil).(*window)
	if err := w.pin(publishAcknowledgementTimeout); err != nil {
		t.Fatalf("pin the window's connection: %v", err)
	}
	flushWithin := func(deadline time.Time) error {
		t.Helper()
		before := observe(w.conn)
		if err := w.conn.Publish(subject, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		return client.confirmFlushed(context.Background(), w.conn, subject, before, deadline, clientWindow{})
	}
	// The control keeps testnats.Context's deadline, with time left to flush. Its independent
	// window clock stands still, so the server must confirm the flush.
	control, _ := testnats.Context(t).Deadline()
	if err := flushWithin(control); err != nil {
		t.Fatalf("control: a flush with its window to spend answered %v", err)
	}

	spent := flushWithin(time.Unix(1, 0)) // a moment long past, read from no clock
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
		client := serverClient(t, proxy.URL(),
			WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))),
			WithWriteDeadline(UntilGiveUp(t)),
			WithWindowClock(fake),
		)
		conn := client.Connection()
		if err := conn.Publish("notifications.team.flush-timeout", []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}

		proxy.FreezeServerReplies()
		flushed := runCall(func() (struct{}, error) {
			return struct{}{}, client.flushWithin(t.Context(), conn, timeout, clientWindow{})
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
}
