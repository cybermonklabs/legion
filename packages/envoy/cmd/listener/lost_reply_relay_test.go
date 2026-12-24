package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReplyListener is a listener's /v1 routes and session consumers on a server of their own,
// with every NATS connection of the listener through a hold (testnats.ReplyHold), the server's own
// URL for the stand-ins and reads a test makes beside it, and the listener's own client, whose
// connection the registry's and the session store's reads go through.
func heldReplyListener(t *testing.T) (*sessionConsumerRig, *testnats.ReplyHold, string, *bus.Client) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return newSessionConsumerRigOn(t, client, hold.URL()), hold, url, client
}

// A relay restart reads the session's interest row under the session's lock (sessionRelays.restart),
// and a read whose reply the connection's drop lost fails at the drop and gives that lock up, before
// the read's own deadline (sessionConsumerCallTimeout) fires: a registration of the session, which
// takes the same lock, is answered 200, and the relay restarts the session's consumer on the new
// connection and delivers a message stored after the drop. This is the session-lock half of the
// held-reconnect harness the fix was measured with, where 7 of 30 registrations after a held
// reconnect answered 503 at main.
//
// What the row decides is that order, not a time. The hold cuts the listener's connections and
// refuses every reconnect (testnats.ReplyHold.Cut) until the row has seen the lock given up, so a
// restart whose read fails only at the reconnect cannot pass; the lock must be given up while the
// listener is still disconnected. The row sees the rest through the restart's own cause: the
// restart logs the read as one that lost its connection (connectionLost), which a read whose own
// deadline fired first never is, since bindRequest names a request lost only while its own context
// runs; a read that waited out its deadline logs "could not read the session's interests". Every
// wait is bounded by the test's deadline alone (testwait's give-up).
//
// What the row cannot tell apart: a request that finds the connection down also ends its life
// (bus's requestLife), and the registry watchers on this client probe their bucket's stream every
// 2 s (kvwatch's streamProbeInterval), here as in a deployed listener. So with the drop's own report
// and the disconnect callback both taken out, the row still passes at the next probe, about 2 s
// after the drop. The bus rows in internal/bus/lost_reply_test.go, whose bare client makes no other
// request, decide the drop's own report; this row decides the listener's side: the restart's read
// is bound, answers relayReconnected and gives the lock up.
//
// The control is the same row at main a97cd59397 (and 44a1f1fb97): the restart holds the lock
// until its read's deadline, sessionConsumerCallTimeout (5 s), fires, and logs that read as one
// it could not make.
func TestARelayRestartWhoseInterestReadTheDropCutOffGivesTheSessionUpAndRestarts(t *testing.T) {
	t.Parallel()
	rig, hold, url, client := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	const sessionID = "ses_lost_restart"
	// Registered while the listener holds no durable binding, so no relay restarts the
	// session's consumer until the hold is in place.
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	// The interest row read is a KV direct get, which sends no flush behind it: it waits for its
	// reply from the moment the hold withholds it.
	held := hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".")
	relays.setOwned(true)
	testwait.Receive(t, "the relay restart to read an interest row (the hold to withhold its reply)", held.Withheld())

	// The restart holds the session's lock over the read whose reply the hold keeps from it; a
	// registration of the session takes the same lock.
	locked := make(chan time.Time, 1)
	go func() {
		unlock := rig.deps.consumers.locks.lock(sessionID)
		locked <- time.Now()
		unlock()
	}()
	dropped := time.Now()
	hold.Cut()
	at := testwait.Receive(t, "the relay restart to give the session's lock up", locked)
	// nats.go's own status: client.Connected's flag moves only on the connection's callbacks,
	// which can run after the restart's read was lost at nats.go's report of the drop.
	if client.Connection().IsConnected() {
		t.Fatalf("the session's lock was given up %s after the drop only once the listener was connected again, want it given up while the listener was disconnected", at.Sub(dropped))
	}
	t.Logf("the session's lock was given up %s after the drop, the listener still disconnected", at.Sub(dropped))
	// The restart logs its read's end after it gives the lock up (storedFilterFailed).
	const lost, ranOut = "session relay lost its NATS connection to read the session's interests", "session relay could not read the session's interests"
	testwait.Until(t, "the relay restart to log the end of its read (the last read is whether it had)", func() (bool, bool) {
		logs := rig.harness.logs.String()
		logged := strings.Contains(logs, lost) || strings.Contains(logs, ranOut)
		return logged, logged
	})
	if logs := rig.harness.logs.String(); !strings.Contains(logs, lost) || strings.Contains(logs, ranOut) {
		t.Fatalf("the relay restart's read ended other than at the drop, before its own deadline: want %q and not %q in the listener log", lost, ranOut)
	}
	// Only now can the listener reconnect: what follows runs on the new connection.
	hold.Restore()

	recorder := httptest.NewRecorder()
	sent := time.Now()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration sent after the drop answered %d %s after %s, want 200", recorder.Code, recorder.Body.String(), time.Since(sent))
	}
	t.Logf("the registration sent after the drop answered 200 in %s", time.Since(sent))

	// The relay restarts on the new connection: a message stored now reaches the session.
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	item := listenerTestEnvelope(contracts.AgentSubject(contracts.NoProject, sessionID), "lost-restart")
	if _, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a message for the session: %v", err)
	}
	frame := standIn.receive(t, 1)[0]
	collected := time.Now()
	if frame.item.EventID != item.EventID {
		t.Fatalf("the relay delivered %s, want the message stored after the drop, %s", frame.item.EventID, item.EventID)
	}
	t.Logf("the relay delivered the message stored after the drop by %s after the drop", collected.Sub(dropped))
}

// A registration confirms its session's consumer once it has written the session's entry
// (sessionDelivery.confirmRegistered), under the session's lock: it reads the session's record and
// row and creates the consumer again where a delete took it away. A confirm whose record read the
// connection's drop cut off is made again on the new connection, so a consumer deleted between
// the registration's consumer call and its confirm is there once the registration has answered.
//
// The control is the same row at main a97cd59397 (and 44a1f1fb97): the confirm's read waits for
// its budget, sessionConsumerCallTimeout (5 s), fails, and repairs nothing, so the registration
// answers with the session holding no consumer.
func TestARegistrationsConfirmWhoseReadTheDropCutOffIsMadeAgainOnTheNewConnection(t *testing.T) {
	t.Parallel()
	rig, hold, url, _ := heldReplyListener(t)
	const sessionID = "ses_lost_confirm"
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	// The first confirm pass takes the consumer away, as a delete on another listener does
	// between this registration's consumer call and its entry write, and holds the reply to the
	// session record read the pass makes next.
	var held atomic.Pointer[testnats.HeldReplies]
	var first atomic.Bool
	rig.deps.consumers.beforeRepairPlan = func() {
		if !first.CompareAndSwap(false, true) {
			return
		}
		if err := js.DeleteConsumer(bus.Stream, name); err != nil {
			t.Errorf("delete the session's consumer under the confirm: %v", err)
		}
		held.Store(hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.SessionBucket + "."))
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		answered <- recorder
	}()
	testwait.Until(t, "the registration's confirm to make a pass (the last read is whether it had)", func() (bool, bool) {
		passed := held.Load() != nil
		return passed, passed
	})
	testwait.Receive(t, "the confirm to read a session record (the hold to withhold its reply)", held.Load().Withheld())
	dropped := time.Now()
	hold.Drop()
	recorder := testwait.Receive(t, "an answer of the registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration answered %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	t.Logf("the registration answered 200 %s after the drop", time.Since(dropped))
	if _, err := js.ConsumerInfo(bus.Stream, name); err != nil {
		t.Fatalf("the session holds no consumer once its registration answered: %v", err)
	}
}

// A registration whose read of the stream's identity and first sequence the connection's drop cut
// off reads both again on the new connection (bus.Reconnected), so a resume point below the
// stream's first sequence is still told: the session's entry records it as its told resume point
// (ToldResumeGap), which only that comparison writes. The answer's gap alone does not tell the
// retry's read apart here, since the new session's consumer is created below the first sequence
// and its create reports that gap itself. A retry that read the identity alone compares the resume
// point with a first sequence of 0 and records no told point.
func TestAResumeGapIsToldWhenTheRegistrationsStreamReadIsLostWithItsConnection(t *testing.T) {
	t.Parallel()
	rig, hold, _, _ := heldReplyListener(t)
	const sessionID = "ses_resume_gap_lost_read"
	agent := contracts.LegacyAgentSubject(sessionID)
	gone := rig.store(t, agent)
	kept := rig.store(t, agent)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	body := consumerResumeRegistration(sessionID, "e", rig.streamID(t), gone-1)
	held := hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		answered <- recorder
	}()
	testwait.Receive(t, "the registration to read the stream (the hold to withhold its reply)", held.Withheld())
	hold.Drop()
	recorder := testwait.Receive(t, "an answer of the registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration answered %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	answer := subscribeAnswer{raw: recorder.Body.String()}
	if err := json.Unmarshal([]byte(answer.raw), &answer); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", answer.raw, err)
	}
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Fatalf("answer %s, want gap true: the resume point %d is below the stream's first sequence %d", answer.raw, gone-1, kept)
	}
	entry, err := rig.harness.sessions.Refresh(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	if told := entry.ToldResumeGap; told == nil || told.Seq != gone-1 {
		t.Fatalf("the entry of %s records the told resume point %+v, want %d, the resume point below the stream's first sequence %d", sessionID, told, gone-1, kept)
	}
}

// refusalWindow is how long the hub refuses the listener's connection in the row below, longer
// than a registration's budget on the machine's clock (sendRequestBudget, 3.5 s). The rig holds
// that budget (holdRouteBounds), so the registration sent at the cut is not answered 503 at its
// end: it waits out the window and is the one answered 200 once the admit lets the connection back.
const refusalWindow = 4 * time.Second

// A hub that refuses the listener's connection for a while and then admits it again has the
// listener answer a registration 200 within one reconnect wait of the admit: the requests a
// registration retries on the new connection (bus.Reconnected) wait for the reconnect event
// itself, with no backoff of their own, so they add nothing to nats.go's own reconnect wait
// (connect.go's options: one second, no backoff). The hub's refusal is the proxy refusing every
// dial (testnats.Proxy.Cut), as a hub whose auth service refuses each connect is to a client that
// retries in place. Registrations are sent back to back, each once the one before it answered,
// as the held-reconnect harness sends them in timing mode.
//
// What this does not measure is the plugins' own reconnect to the hub, which a broker-token session
// makes on its broker client's jittered redial backoff, capped at 20 s: that is the session's link,
// and its registration reaches the listener over HTTP, not over it.
//
// This row keeps a time bound, because a time is what it measures: how long the outage lasts after
// the admit. The bound is nats.go's reconnect wait of one second (connect.go's options) plus the
// round trips of a registration, 2.5 s in all. The first 200 came 123 ms to 246 ms after the admit
// in every run measured, at 5-minute loads of 500 to 950 on a 288-CPU box, so the bound stands ten
// times over the slowest. Every other wait of the row is bounded by the test's deadline alone.
//
//nolint:paralleltest // the first registration must answer 200 within 2.5 s of the admit.
func TestARegistrationAfterARefusalWindowAnswersWithinAReconnectWaitOfTheAdmit(t *testing.T) {
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigOn(t, client, proxy.URL())
	const sessionID = "ses_refusal_window"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	proxy.Cut()
	testwait.Until(t, "the listener's client to read its connection down once the proxy was cut (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	type answer struct {
		status int
		at     time.Time
	}
	answers := make(chan answer, 64)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
			select {
			case answers <- answer{status: recorder.Code, at: time.Now()}:
			case <-stop:
				return
			}
			if recorder.Code == http.StatusOK {
				return
			}
		}
	}()
	// The refusal window's span is the row's subject, not a wait for a fact: the row measures how
	// soon after an outage of that length a registration answers 200, so it holds the proxy cut for
	// it on the real clock.
	time.Sleep(refusalWindow)
	admitted := time.Now()
	proxy.Restore()
	refused := 0
	for {
		got := testwait.Receive(t, fmt.Sprintf("a registration to answer 200 (%d answered otherwise so far)", refused), answers)
		if got.status != http.StatusOK {
			refused++
			continue
		}
		took := got.at.Sub(admitted)
		t.Logf("the first registration answered 200 %s after the admit; %d answered otherwise before it", took, refused)
		if took < 0 {
			t.Fatalf("a registration answered 200 %s before the admit, inside the refusal window", -took)
		}
		if took > 2500*time.Millisecond {
			t.Fatalf("the first registration answered 200 %s after the admit, want within one reconnect wait (1 s) and a registration's round trips (2.5 s)", took)
		}
		return
	}
}
