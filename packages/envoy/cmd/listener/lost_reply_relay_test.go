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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldReplyListener(t *testing.T) (*sessionConsumerRig, *testnats.ReplyHold, string, *bus.Client) {
	t.Helper()
	return heldReplyListenerOn(t, testnats.URL(t))
}

func heldReplyListenerOn(t *testing.T, url string) (*sessionConsumerRig, *testnats.ReplyHold, string, *bus.Client) {
	t.Helper()
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return newSessionConsumerRigOn(t, client, hold.URL()), hold, url, client
}

// If this test fails because it is brittle, delete it.
func TestARelayRestartWhoseInterestReadTheDropCutOffGivesTheSessionUpAndRestarts(t *testing.T) {
	t.Parallel()
	rig, hold, url, client := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	const sessionID = "ses_lost_restart"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	held := hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".")
	relays.setOwned(true)
	testwait.Receive(t, "the relay restart to read an interest row (the hold to withhold its reply)", held.Withheld())

	locked := make(chan time.Time, 1)
	go func() {
		unlock := rig.deps.consumers.locks.lock(sessionID)
		locked <- time.Now()
		unlock()
	}()
	dropped := time.Now()
	hold.Cut()
	at := testwait.Receive(t, "the relay restart to give the session's lock up", locked)
	if client.Connection().IsConnected() {
		t.Fatalf("the session's lock was given up %s after the drop only once the listener was connected again, want it given up while the listener was disconnected", at.Sub(dropped))
	}
	t.Logf("the session's lock was given up %s after the drop, the listener still disconnected", at.Sub(dropped))
	const lost, ranOut = "session relay lost its NATS connection to read the session's interests", "session relay could not read the session's interests"
	testwait.Until(t, "the relay restart to log the end of its read (the last read is whether it had)", func() (bool, bool) {
		logs := rig.harness.logs.String()
		logged := strings.Contains(logs, lost) || strings.Contains(logs, ranOut)
		return logged, logged
	})
	if logs := rig.harness.logs.String(); !strings.Contains(logs, lost) || strings.Contains(logs, ranOut) {
		t.Fatalf("the relay restart's read ended other than at the drop, before its own deadline: want %q and not %q in the listener log", lost, ranOut)
	}
	hold.Restore()

	recorder := httptest.NewRecorder()
	sent := time.Now()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration sent after the drop answered %d %s after %s, want 200", recorder.Code, recorder.Body.String(), time.Since(sent))
	}
	t.Logf("the registration sent after the drop answered 200 in %s", time.Since(sent))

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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // sendRequestBudget's 3.5 s from the registration's arrival must hold the create of the session's consumer, nats.go's one-second reconnect wait and the confirm's pass made again after it.
func TestARegistrationsConfirmWhoseReadTheDropCutOffIsMadeAgainOnTheNewConnection(t *testing.T) {
	rig, hold, url, _ := heldReplyListener(t)
	// The routes are put back on the real clock, which the rig holds (holdRouteBounds): a confirm
	// read the drop does not end waits out the registration's budget, and only the clock ends that
	// budget. The session consumer calls stay on the rig's held clock, so the registration waits
	// for its create of the session's consumer to land (consumerCreateGrace) and the first repair
	// of that consumer is the registration's confirm: a create still in flight when the
	// registration answers is repaired by its landing (sessionDelivery.land), which the answer
	// does not wait for.
	rig.deps.clock = clock.Real()
	const sessionID = "ses_lost_confirm"
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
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

const refusalWindow = 4 * time.Second

// If this test fails because it is brittle, delete it.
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
