//go:build testhooks

package bus

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestAClientsRequestAnsweredOnceItsLinkChangedEndsItsInboxOffItsGoroutine(t *testing.T) {
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	responder := testnats.Connect(t, testnats.URL(t))
	subject := fmt.Sprintf("held-handshake.answer.%d", time.Now().UnixNano())
	responded := make(chan struct{}, 2)
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
		if err := msg.Respond([]byte("answer")); err == nil {
			responded <- struct{}{}
		}
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	before := conn.NumSubscriptions()

	waiting := make(chan struct{}, 2)
	goOn := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(goOn) }) }
	t.Cleanup(letGo)
	replyWait := func() {
		waiting <- struct{}{}
		<-goOn
	}
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	type answer struct {
		what  string
		reply *nats.Msg
		err   error
	}
	answers := make(chan answer, 2)
	ctx := testwait.Context(t)
	go func() {
		reply, err := client.requestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"held-handshake"}})
		answers <- answer{what: "requestCore", reply: reply, err: err}
	}()
	go func() {
		reply, err := client.requestConfirmed(ctx, subject, []byte("{}"))
		answers <- answer{what: "requestConfirmed", reply: reply, err: err}
	}()
	beforeAnAnswer := func(what string, fact <-chan struct{}) {
		t.Helper()
		select {
		case <-fact:
		case a := <-answers:
			t.Fatalf("control: %s answered while the row waited for %s: %v", a.what, what, a.err)
		case <-testwait.Context(t).Done():
			t.Fatalf("control: gave up waiting for %s at the test's deadline", what)
		}
	}
	for range 2 {
		beforeAnAnswer("a request to begin its wait for the reply", waiting)
	}
	for range 2 {
		beforeAnAnswer("the responder to answer a request", responded)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control: flush the responder: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control: flush the client's connection: %v", err)
	}
	if subscribed := conn.NumSubscriptions() - before; subscribed < 2 {
		t.Fatalf("control: the requests hold %d subscriptions on the connection, want their two inboxes", subscribed)
	}

	hold.HoldReconnect(t, conn)
	attempt := hold.Attempts()
	letGo()
	guard := time.NewTimer(heldBound + heldMargin)
	defer guard.Stop()
	got := map[string]answer{}
	for len(got) < 2 {
		select {
		case a := <-answers:
			got[a.what] = a
		case <-guard.C:
			var late []string
			for _, what := range []string{"requestCore", "requestConfirmed"} {
				if _, ok := got[what]; !ok {
					late = append(late, what)
				}
			}
			t.Fatalf("%v gave no answer within %s of the hold: its inbox's end waited for nats.go's lock", late, heldBound+heldMargin)
		}
	}
	if after := hold.Attempts(); after != attempt {
		t.Fatalf("the requests answered only after %d more handshake attempt(s) had reached the hold: they waited out the attempt held when they went on", after-attempt)
	}
	testnats.RequireLockHeld(t, conn)
	for _, what := range []string{"requestCore", "requestConfirmed"} {
		if a := got[what]; a.err != nil || a.reply == nil || string(a.reply.Data) != "answer" {
			t.Errorf("%s whose answer was in its inbox answered %v (reply %v), want the responder's answer", what, a.err, a.reply)
		}
	}
	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "every request's inbox to be gone once the hold was released")
}
