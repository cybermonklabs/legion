package bus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAHeldStateReadEndsAtTheEarlierOfTheRequestsAndTheWindowsDeadline(t *testing.T) {
	t.Parallel()
	const soon = 200 * time.Millisecond
	for _, row := range []struct {
		name            string
		request, window time.Duration
		want, not       error
	}{
		{"the window's comes first", time.Hour, soon, ErrWindowDeadline, ErrUnavailable},
		{"the request's comes first", soon, time.Hour, ErrUnavailable, ErrWindowDeadline},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t)
			conn := client.Connection()
			windowEnds := time.Now().Add(time.Hour)
			w := client.WindowUntil(func() time.Time { return windowEnds }).(*window)
			if err := w.pinToSend(); err != nil {
				t.Fatalf("pin the window: %v", err)
			}
			release := hold.HoldWriteLockUnfrozen(t, conn)
			defer release()
			start := time.Now()
			windowEnds = start.Add(row.window)
			read := runCall(func() (connState, error) { return w.observeToSend(start.Add(row.request)) })
			_, err := read.await(t, "the held read of the connection's state to end at the earlier deadline")
			if took := time.Since(start); took < soon {
				t.Fatalf("the read ended after %s, before the earlier deadline at %s: %v", took, soon, err)
			}
			if !errors.Is(err, row.want) || errors.Is(err, row.not) {
				t.Fatalf("the read answered %v, want %v and not %v", err, row.want, row.not)
			}
		})
	}
}

func TestABatchWhoseCommitAnswerIsLostEndsAtTheCommitsOwnFiveSeconds(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client, err := ConnectOwningStream([]string{proxy.URL()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	items := internalBatchItems()
	held := proxy.WithholdPublishAck(Stream, uint64(len(items)))
	defer held.Release()
	start := time.Now()
	sends := client.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(items))
	testwait.Receive(t, "the commit's answer to be withheld", held.Held())
	silent := proxy.Withhold("", "")
	defer silent.Release()
	outcome := testwait.Receive(t, "the batch to end", sends.Outcome)
	if took := time.Since(start); took < publishAcknowledgementTimeout {
		t.Fatalf("the batch ended after %s, before its commit's %s: %+v", took, publishAcknowledgementTimeout, outcome)
	}
	if !errors.Is(outcome.Err, ErrNotAcknowledged) || !strings.Contains(outcome.Err.Error(), context.DeadlineExceeded.Error()) || outcome.Sent != len(items) {
		t.Fatalf("the batch answered %+v, want all %d sent and not acknowledged at its commit's own deadline", outcome, len(items))
	}
}

func TestABatchGateOnAConnectionThatReportsNoVersionRefusesWithoutAWait(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)
	if err := w.pinToSend(); err != nil {
		t.Fatalf("pin the window: %v", err)
	}
	server.Stop(t)
	waitNotConnected(t, w.conn)
	if _, err := w.batchGate(t.Context()); !errors.Is(err, ErrNoServerVersion) {
		t.Fatalf("the gate over a connection that reports no version answered %v, want %v", err, ErrNoServerVersion)
	}
}
