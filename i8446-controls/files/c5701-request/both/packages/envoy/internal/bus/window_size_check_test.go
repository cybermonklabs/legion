package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A window's request past the max payload answers ErrTooLarge without reaching requestSubscribed,
// the seam that runs right after its reply inbox's subscribe, and leaves the connection holding
// the subscriptions it held before. A reconnect's handshake that begins after that subscribe holds
// the request's pre-send state read (observeToSend) until the request's deadline, and the seam
// holds such a handshake. A size check moved between the subscribe and the seam, which ends its
// inbox on its refusal, passes this row: the window-request cell of
// TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext reads the account's
// count of subscriptions across the refusal.
//
//nolint:paralleltest // reads readFloor, which serial tests in this package swap.
func TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait(t *testing.T) {
	t.Log("FORCED c5701-request")
	client, hold := heldHandshakeClient(t, answered(t, WithWindowClock(clocktest.Held()), WithSizeCheckClock(clocktest.Held()))...)
	conn := client.Connection()
	before := conn.NumSubscriptions()
	subject := fmt.Sprintf("held-handshake.window.oversized.%d", time.Now().UnixNano())
	item := contracts.Envelope{EventID: "evt-oversized-window-request", Topic: subject, Payload: strings.Repeat("p", int(conn.MaxPayload())+1)}
	w := client.WindowUntil(nil).(*window)
	entered, proceed := make(chan struct{}), make(chan struct{})
	subscribed := func() {
		close(entered)
		<-proceed
	}
	w.requestSubscribed.Store(&subscribed)
	t.Cleanup(func() { w.requestSubscribed.Store(nil) })
	type result struct {
		wait func() error
		err  error
	}
	done := make(chan result, 1)
	go func() {
		wait, err := w.request(subject, item, RequestOptions{MsgID: "oversized-held", Timeout: heldBound})
		done <- result{wait: wait, err: err}
	}()
	var res result
	seamRan := false
	ctx := testwait.Context(t)
	select {
	case <-entered:
		seamRan = true
		hold.HoldReconnectUntilEnded(t, conn)
		t.Cleanup(hold.Release)
		close(proceed)
		res = testwait.Receive(t, "the oversized request whose subscribe met a held handshake to answer", done)
	case res = <-done:
	case <-ctx.Done():
		t.Fatal("the oversized request neither answered nor subscribed its reply inbox before the shared give-up")
	}
	if seamRan {
		releaseUntilConnected(t, hold, conn)
	}
	if !errors.Is(res.err, ErrTooLarge) || res.wait != nil {
		t.Fatalf("a window request past the max payload: want ErrTooLarge, got %v", res.err)
	}
	if seamRan {
		t.Error("a window request past the max payload reached requestSubscribed, the seam after its reply inbox's subscribe, before it answered")
	}
	if after := conn.NumSubscriptions(); after != before {
		t.Errorf("the connection holds %d subscriptions after the refused request, want %d: the refused request left an inbox subscribed", after, before)
	}
}

// A window's send whose deadline passes while its size check waits to read the max payload of the
// window's connection writes nothing and answers ErrWindowDeadline: the window never writes at or
// past its deadline (WindowUntil), and that read waits for nats.go's connection lock, which a write
// to a slow socket holds (HoldWriteLockUnfrozen). The window, pinned by an earlier send the stream
// stored, runs on a fake clock that moves only when the row moves it (WithWindowClock), and the
// read's own bound runs on a size-check clock the row never moves (WithSizeCheckClock), so only the
// window's deadline can end the read. The row waits for the read's bound to be armed at the
// window's deadline, moves the window clock past that deadline, and only then lets the lock go, so
// the read answers after its bound has ended, within readWithin's floor, which the row raises to the
// shared give-up (readFloor). The send runs on a goroutine of its own, since PublishStoredAsync
// makes it on its caller's. A marker published after it on the same connection is the one message
// on its subject once the stream has stored the marker, so the send wrote nothing before it.
//
//nolint:paralleltest // it changes readFloor, which every readWithin in the process reads.
func TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing(t *testing.T) {
	raiseReadFloorToTheGiveUp(t)
	windowClock := clocktest.New(time.Unix(0, 0))
	client, hold := heldHandshakeClient(t, answered(t, WithReplicas(1), WithWindowClock(windowClock), WithSizeCheckClock(clocktest.Held()))...)
	deadline := windowClock.Now().Add(time.Minute)
	w := client.WindowUntil(func() time.Time { return deadline })

	subject, item, msgID := windowEnvelope("ses_window_deadline_pinned")
	var pinned <-chan error
	testwait.Returns(t, "the window's first send, which pins it", func() { pinned = w.PublishStoredAsync(subject, item, msgID) })
	if err := testwait.Receive(t, "the stream's answer to the window's first send", pinned); err != nil {
		t.Fatalf("control: the window's first send = %v, want it stored", err)
	}

	release := hold.HoldWriteLockUnfrozen(t, client.Connection())
	subject, item, msgID = windowEnvelope("ses_window_deadline_late")
	sent := make(chan (<-chan error), 1)
	go func() { sent <- w.PublishStoredAsync(subject, item, msgID) }()
	windowClock.AwaitArmedAt(t, "the bound of the send's read of the max payload, at the window's deadline", deadline)
	windowClock.Set(deadline.Add(time.Millisecond))
	release()
	outcome := testwait.Receive(t, "the send whose deadline passed during its size check to return", sent)
	if err := testwait.Receive(t, "the answer of the send whose deadline passed during its size check", outcome); !errors.Is(err, ErrWindowDeadline) {
		t.Fatalf("a window send whose deadline passed while its size check read the max payload = %v, want ErrWindowDeadline", err)
	}

	if _, err := client.JS().Publish(subject, []byte("marker"), nats.Context(testnats.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	if held := info.State.Subjects[subject]; held != 1 {
		t.Fatalf("the stream holds %d messages on %s once it stored the marker, want the marker alone: the send past the window's deadline was written", held, subject)
	}
}
