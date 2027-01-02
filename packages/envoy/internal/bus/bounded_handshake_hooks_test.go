//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestARequestWaitingForItsReplyAnswersAtItsEndWhenAHandshakeIsHeldUnderIt(t *testing.T) {
	const forwardWindow = 4 * time.Second
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	silent := testnats.Connect(t, testnats.URL(t))
	subject := fmt.Sprintf("held-handshake.silent.%d", time.Now().UnixNano())
	arrived := make(chan struct{}, 3)
	if _, err := silent.Subscribe(subject, func(*nats.Msg) { arrived <- struct{}{} }); err != nil {
		t.Fatalf("subscribe the silent subscriber: %v", err)
	}
	if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent subscriber: %v", err)
	}
	before := conn.NumSubscriptions()

	type answer struct {
		what string
		err  error
		at   time.Time
	}
	answers := make(chan answer, 3)
	waiting := make(chan struct{}, 2)
	replyWait := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
	ctx := testwait.Context(t)
	go func() {
		_, err := client.RequestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"held-handshake"}})
		answers <- answer{what: "RequestCore", err: err, at: time.Now()}
	}()
	go func() {
		_, err := client.requestConfirmed(ctx, subject, []byte("{}"))
		answers <- answer{what: "requestConfirmed", err: err, at: time.Now()}
	}()
	forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{EventID: "evt-held-handshake-forward", Topic: subject}, "held-handshake-forward", forwardWindow, Keep{})
	if err != nil {
		t.Fatalf("control: the forward's send answered %v, want it sent", err)
	}
	go func() {
		_, err := forward.Wait()
		answers <- answer{what: "PendingForward.Wait", err: err, at: time.Now()}
	}()
	beforeAnAnswer := func(what string, fact <-chan struct{}) {
		t.Helper()
		select {
		case <-fact:
		case got := <-answers:
			t.Fatalf("control: %s answered while the row waited for %s: %v", got.what, what, got.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("control: gave up waiting for %s at the test's deadline", what)
		}
	}
	for range 3 {
		beforeAnAnswer("a request to reach the silent subscriber", arrived)
	}
	for range 2 {
		beforeAnAnswer("a request to begin its wait for the reply", waiting)
	}
	select {
	case got := <-answers:
		t.Fatalf("control: %s answered %v before the hold, so it was not waiting for its reply when the connection dropped", got.what, got.err)
	default:
	}

	reports := watchStatus(t, conn)
	hold.HoldReconnect(t, conn)
	attempt := hold.Attempts()
	dropped := testwait.Receive(t, "nats.go's report of the drop", reports.lost).at
	ends := map[string]time.Time{"RequestCore": dropped, "requestConfirmed": dropped, "PendingForward.Wait": dropped}
	guard := time.NewTimer(heldBound + heldMargin)
	defer guard.Stop()
	got := map[string]answer{}
	for range 3 {
		select {
		case a := <-answers:
			got[a.what] = a
		case <-guard.C:
			t.Fatalf("only %d of 3 requests answered within 1 s of their ends while nats.go's lock was held: the others waited for the lock", len(got))
		}
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the requests answered only after %d more handshake attempt(s) had reached the hold: they waited out the attempt held when they ended", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	for what, end := range ends {
		if late := got[what].at.Sub(end); late > heldBound+heldMargin {
			t.Errorf("%s answered %s after its end, want within %s", what, late, heldBound+heldMargin)
		}
	}
	for _, what := range []string{"RequestCore", "requestConfirmed", "PendingForward.Wait"} {
		if err := got[what].err; !errors.Is(err, ErrRequestLostWithConnection) {
			t.Errorf("%s answered %v at the drop, want ErrRequestLostWithConnection", what, err)
		}
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "every reply inbox the requests left to unsubscribe to be gone once the hold was released")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAWindowRequestAnswersAtItsDeadlineWhenAHandshakeIsHeldBeforeItsSend(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	silent := testnats.Connect(t, testnats.URL(t))
	subject := fmt.Sprintf("held-handshake.window.%d", time.Now().UnixNano())
	arrived := make(chan *nats.Msg, 4)
	if _, err := silent.ChanSubscribe(subject, arrived); err != nil {
		t.Fatalf("subscribe the silent subscriber: %v", err)
	}
	if err := silent.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent subscriber: %v", err)
	}
	item := contracts.Envelope{EventID: "evt-held-handshake-window", Topic: subject}
	w := client.WindowUntil(nil).(*window)
	before := conn.NumSubscriptions()
	control, err := w.request(subject, item, RequestOptions{MsgID: "held-handshake-window-control", Timeout: heldBound})
	if err != nil {
		t.Fatalf("control: a request before the hold was refused before it was sent: %v", err)
	}
	testwait.Receive(t, "control: a request before the hold to reach the subscriber", arrived)
	if _, err := control(); !errors.Is(err, ErrNotAcknowledged) {
		t.Fatalf("control: a request before the hold answered %v, want ErrNotAcknowledged", err)
	}
	inboxesGone := func(when string) {
		t.Helper()
		untilSubscriptions(t, conn, before, "the requests' inboxes to be gone "+when)
	}
	inboxesGone("before the hold")

	var (
		attempt  int64
		deadline time.Time
	)
	holdHere := func() {
		hold.HoldReconnect(t, conn)
		attempt = hold.Attempts()
	}
	deadlineSet := func(at time.Time) { deadline = at }
	w.requestSubscribed.Store(&holdHere)
	w.requestDeadlineSet.Store(&deadlineSet)
	wait, err := w.request(subject, item, RequestOptions{MsgID: "held-handshake-window", Timeout: heldBound})
	answered := time.Now()
	w.requestSubscribed.Store(nil)
	w.requestDeadlineSet.Store(nil)
	if wait != nil {
		t.Fatal("the request was sent although its read of the connection's state met a held handshake")
	}
	if deadline.IsZero() {
		t.Fatal("the request answered before it set its deadline: its read of the connection's state never began")
	}
	if late := answered.Sub(deadline); late > heldMargin {
		t.Fatalf("the request answered %s after its deadline, want within %s: its read waited for nats.go's lock", late, heldMargin)
	}
	if answered.Before(deadline) {
		t.Errorf("the request answered %s before its deadline", deadline.Sub(answered))
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the request answered only after %d more handshake attempt(s) had reached the hold: it waited out the attempt held when it read", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	const unread = "bus: the read of NATS's connection state drew no answer within the window: context deadline exceeded"
	if !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrReconnecting) || !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), unread) {
		t.Errorf("the request whose read met a held handshake answered %v, want ErrUnsent wrapping ErrReconnecting, ErrUnavailable and context.DeadlineExceeded, reading %q", err, unread)
	}

	releaseUntilConnected(t, hold, conn)
	inboxesGone("once the hold was released")
	select {
	case msg := <-arrived:
		t.Fatalf("the request whose read met a held handshake reached the subscriber: %s", msg.Data)
	case <-time.After(500 * time.Millisecond):
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAWindowRequestAnsweredOnceItsLinkChangedEndsItsInboxOffItsGoroutine(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_handshake_window_answer_%d", time.Now().UnixNano()))
	item := contracts.Envelope{EventID: "evt-held-handshake-window-answer", Topic: subject}
	w := client.WindowUntil(nil).(*window)
	before := conn.NumSubscriptions()

	var (
		attempt int64
		held    time.Time
	)
	holdOnAnswer := func(replies <-chan *nats.Msg) {
		testwait.Until(t, "control: the stream's acknowledgement to reach the request's inbox (the last read is how many replies the inbox held)",
			func() (int, bool) { return len(replies), len(replies) > 0 })
		hold.HoldReconnect(t, conn)
		attempt = hold.Attempts()
		held = time.Now()
	}
	w.requestWaitBegins.Store(&holdOnAnswer)
	t.Cleanup(func() { w.requestWaitBegins.Store(nil) })
	timeout := 24 * time.Hour
	if end, bounded := testwait.GiveUpAt(t); bounded {
		timeout = time.Until(end)
	}
	wait, err := w.request(subject, item, RequestOptions{MsgID: ForwardMsgID("held-handshake-window-answer", subject), Timeout: timeout})
	if err != nil {
		t.Fatalf("control: the request was refused before it was sent: %v", err)
	}
	_, answer := wait()
	took := time.Since(held)
	if took > heldBound+heldMargin {
		t.Fatalf("the request answered %s after the handshake was held, want within %s: its inbox's end waited for nats.go's lock", took, heldBound+heldMargin)
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the request answered only after %d more handshake attempt(s) had reached the hold: it waited out the attempt held when its wait began", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	if answer != nil {
		t.Errorf("the request whose acknowledgement was in its inbox answered %v, want nil", answer)
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "the request's inbox to be gone once the hold was released")
}
