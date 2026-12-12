package bus

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A request of the client's own whose reply is waiting in its inbox when nats.go begins a
// reconnect's handshake answers at once, and its inbox ends off its goroutine. Each of these
// requests unsubscribes on its own goroutine only for a reply it took while the connection is still
// in the life its inbox was subscribed in (endReplies): the probe's request (RequestCore), a
// session consumer's request (requestConfirmed) and a role forward's wait for the stream
// (PendingForward.Wait). A wait that counted any reply it took as one over a live link, also one it
// took from the inbox once the connection changed, would unsubscribe on its own goroutine, which
// waits for nats.go's connection lock. The request would then answer only when the attempt ends,
// at the client's connect timeout (connectTimeout, 5 s).
//
// The row sends the probe and the consumer request to a subject a responder answers, and the
// forward to a subject the stream captures. The probe and the consumer request each stop as their
// wait for the reply begins (the client's replyWaitBegins seam). The responder answers both. The
// server sends the client those answers before the answer to the client's own flush, so once that
// flush is answered, each answer is in its inbox. Once the stream's acknowledgement is in the
// forward's inbox too, the row holds the reconnect's handshake under a connect timeout of the
// test's own (HoldReconnectUntilEnded), so the attempt ends only when the row releases the hold.
// It then waits for the life the three inboxes were subscribed in to end (waitForLifeEnded):
// connLife's drain ends it on a goroutine of its own as it takes nats.go's report of the drop, and
// nothing orders that before the hold takes the attempt, so a request let go before then would take
// its reply in a life still current and rightly end its inbox on its own goroutine, behind the held
// lock. Only then does it let the two requests go on and call the forward's Wait. Each answers
// within the attempt held then (HandshakeHold.AnswersWithinAttempt): the probe and the consumer
// request with the responder's answer, the forward nil. Every inbox is gone once the hold is
// released. Each flush ends at the server's PONG, within the shared wait (testnats.Context).
//
// The controls: the three inboxes are subscribed before the hold; once the three have answered,
// AnswersWithinAttempt reads that the lock is still held and that no later attempt has reached the
// hold. The negative controls make the waits count every reply as one over a live link:
// with stored.go's waits so changed, the probe and the consumer request give no answer while the
// attempt is held; with nats.go's, the forward gives none; either way the attempt ends only at the
// row's release, and the wait for their answers gives up, naming the first that gave none. A life
// that does not end at nats.go's report fails the row at the wait for that end, which gives up.
//
// The forward's window, a minute from its send, is armed on the client's clock (WithClock), a fake
// whose Now stands still and that nothing moves before the test's give-up (clocktest.New,
// movedAtTheGiveUp). The send sets the window's end, and Wait arms it on the fake only once the row
// has staged the held handshake and the end of the life. The fake's Now has not moved since the
// send, so the whole minute is still ahead then, however long the staging took. So the window never
// ends the send or Wait: only the stream's acknowledgement does, however long the stream takes.
// The same fake holds off timers on that clock, the client's life check (lifeCheckEvery) among them,
// so nothing but nats.go's report ends the life the row waits on. The row waits for the send to
// return through the shared wait (testwait.Returns), which names a send that does not.
func TestAClientsRequestAnsweredOnceItsLinkChangedEndsItsInboxOffItsGoroutine(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))), WithReconnectWait(shortReconnectWait))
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
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_held_handshake_client_answer_%d", time.Now().UnixNano()))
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
		reply *nats.Msg
		err   error
	}
	core, confirmed := make(chan answer, 1), make(chan answer, 1)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	go func() {
		reply, err := client.RequestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"held-handshake"}})
		core <- answer{reply: reply, err: err}
	}()
	go func() {
		reply, err := client.requestConfirmed(ctx, subject, []byte("{}"))
		confirmed <- answer{reply: reply, err: err}
	}()
	var forward *PendingForward
	var err error
	testwait.Returns(t, "the forward's send to return, on a client whose clock the row never moves", func() {
		forward, err = client.StartRequestStoredTo(stored, contracts.Envelope{EventID: "evt-held-handshake-client-answer", Topic: stored}, "held-handshake-client-answer", time.Minute, Keep{})
	})
	if err != nil {
		t.Fatalf("control: the forward's send answered %v, want it sent", err)
	}
	// The two requests wait for goOn once their reply wait begins, so neither answers before
	// letGo. Each control wait below reads their answers beside its own channel: a request that
	// answered makes neither fact, and a wait on its channel alone would run on until testwait gives
	// up near the test binary's deadline, naming the fact and not the answer.
	beforeAnAnswer := func(what string, fact <-chan struct{}) {
		t.Helper()
		select {
		case <-fact:
		case a := <-core:
			t.Fatalf("control: RequestCore answered %v while the row waited for %s", a.err, what)
		case a := <-confirmed:
			t.Fatalf("control: requestConfirmed answered %v while the row waited for %s", a.err, what)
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
	// The server takes the responder's answers before it answers the responder's flush, and sends
	// them to the client before it answers the client's own flush.
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control: flush the responder: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control: flush the client's connection: %v", err)
	}
	testwait.Until(t, "the stream's acknowledgement to reach the forward's inbox (the reading is how many replies it holds)", func() (int, bool) {
		pending, _, _ := forward.replies.Pending()
		return pending, pending > 0
	})
	if subscribed := conn.NumSubscriptions() - before; subscribed < 3 {
		t.Fatalf("control: the requests hold %d subscriptions on the connection, want their three inboxes", subscribed)
	}

	life := lifeOf(conn).current()
	hold.HoldReconnectUntilEnded(t, conn)
	waitForLifeEnded(t, life)
	letGo()
	got := make([]answer, 2)
	answers := hold.AnswersWithinAttempt(t, conn, "a request whose answer was in its inbox (RequestCore, requestConfirmed, PendingForward.Wait, in that order)",
		func() error {
			got[0] = <-core
			return got[0].err
		},
		func() error {
			got[1] = <-confirmed
			return got[1].err
		},
		func() error {
			_, err := forward.Wait()
			return err
		})
	for i, what := range []string{"RequestCore", "requestConfirmed"} {
		if a := got[i]; a.err != nil || a.reply == nil || string(a.reply.Data) != "answer" {
			t.Errorf("%s whose answer was in its inbox answered %v (reply %v), want the responder's answer", what, a.err, a.reply)
		}
	}
	if err := answers[2]; err != nil {
		t.Errorf("PendingForward.Wait whose acknowledgement was in its inbox answered %v, want nil", err)
	}

	releaseUntilConnected(t, hold, conn)
	untilSubscriptions(t, conn, before, "every request's inbox to be gone once the hold was released")
}
