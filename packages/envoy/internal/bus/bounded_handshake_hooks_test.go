//go:build testhooks

package bus

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
