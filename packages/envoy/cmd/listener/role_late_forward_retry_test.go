package main

// A late forward the publish route withdrew (withdrawLateForward) is never answered 200, and the
// sender's retry under the same key reaches the role's current holder: after the role came back
// to the withdrawn forward's holder, after a listener restart, on another listener, and more than
// an hour after the withdrawal, for as long as the stream keeps the withdrawal mark's id. The rows
// run on a listener whose NATS user holds natsgrant.Listener's grant exactly, as a hub renders it
// (lateForwardHub), so what the route reads to find a withdrawal needs no grant beyond it.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// lateForwardMachine is the machine id of the crash rig's listener (newListenerDeliveryHarnessOn),
// for which lateForwardHub renders the listener's grant.
const lateForwardMachine = "test-machine"

// lateForwardProcess is the process instance a row's previous holder claims the role under, so a
// row can hand the role back with the release route (releaseRoleThrough).
const lateForwardProcess = "process-of-the-previous-holder"

// lateForwardHub is a server with JetStream whose one account holds two users: listener, held to
// natsgrant.Listener(machine) exactly as a hub renders its static user - its publish allow and deny
// lists and its subscribe list, queue groups included - and sessions, which may publish and
// subscribe to every subject, as a row's session stand-ins, its session's connection and its own
// reads do. It returns the server's URL as each user.
func lateForwardHub(t *testing.T, machine string) (listenerURL, sessionsURL string) {
	t.Helper()
	grant := natsgrant.Listener(machine)
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: { publish: { allow: [%s], deny: [%s] }, subscribe: { allow: [%s] } } },
    { user: sessions, password: sessions }
  ]
}
`, quoted(grant.Publish), quoted(grant.PublishDeny), quoted(grant.Subscribe))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	as := func(user string) string {
		parsed, err := url.Parse(uri)
		if err != nil {
			t.Fatalf("parse the server's URL %q: %v", uri, err)
		}
		parsed.User = url.UserPassword(user, user)
		return parsed.String()
	}
	return as("listener"), as("sessions")
}

// newLateForwardRig is a crash rig whose listener connects as lateForwardHub's listener user, and
// the URL of that user, on which a row starts the listener again or another one (routesOf).
func newLateForwardRig(t *testing.T) (*crashRig, string) {
	t.Helper()
	listenerURL, sessionsURL := lateForwardHub(t, lateForwardMachine)
	rig := newCrashRigAs(t, listenerURL, sessionsURL)
	if machine := rig.cfg().machineID; machine != lateForwardMachine {
		t.Fatalf("the rig's listener runs as machine %q, and its grant is rendered for %q", machine, lateForwardMachine)
	}
	return rig, listenerURL
}

// routesOf is the /v1 routes of another listener of the rig's deployment over the server
// listenerURL names, as machine: a connection, caches, a session delivery and a route record of its
// own, on the row's clock and with the rig's takeover seams. One under the rig's own machine id is
// the rig's listener started again, which remembers nothing the rig's routes did; one under
// another is another listener of the deployment.
func (rig *crashRig) routesOf(listenerURL, machine string) *http.ServeMux {
	rig.t.Helper()
	client, err := bus.ConnectOwningStream([]string{listenerURL}, bus.WithReplicas(1))
	if err != nil {
		rig.t.Fatalf("connect listener %s: %v", machine, err)
	}
	rig.t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(rig.t, client)
	cfg := harness.config
	cfg.now = rig.clock.Now
	cfg.machineID = machine
	cfg.takeoverFaults = rig.harness.config.takeoverFaults
	delivery, err := connectSessionDelivery([]string{listenerURL}, 0, client, cfg.logger)
	if err != nil {
		rig.t.Fatalf("open listener %s's session delivery: %v", machine, err)
	}
	rig.t.Cleanup(delivery.close)
	cfg.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	cfg = wireTestRoleForwarder(rig.t, cfg)
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{
		client:    client,
		registry:  harness.registry,
		sessions:  harness.sessions,
		consumers: delivery,
		delivery:  &cfg,
		confirmed: newConfirmedRecord(rig.t),
	}, machine, cfg.logger)
	return routes
}

// lateWithdrawal is a row's withdrawn late forward: the publish's body, which the row's retry
// sends again under the same key, the forward's event id, and its stream sequence on the previous
// holder's own subject.
type lateWithdrawal struct {
	body    string
	eventID string
	seq     uint64
}

// withdrawLateForwardTo is each row's start. a holds role through the listener that is gone, so no
// relay reads its subject. The publish of message resolves a, and its forward waits inside the
// listener (holdForward) while the role moves - to b, or, where b is empty, to no one, a handing it
// back - and the route's clock moves 56 minutes, past the fence. Released, the stream stores the
// forward on a's own subject, the route withdraws it, since the claim no longer names a, and
// answers 504 delivery_failed naming a and roles.ErrForwardStoredTooLate; the kept lane holds the
// forward's one withdrawal mark.
func withdrawLateForwardTo(t *testing.T, rig *crashRig, a, b, role, message string) lateWithdrawal {
	t.Helper()
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	body, err := json.Marshal(map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": crashSender,
		"message": message, "idempotency_key": uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)) }()
	crashAwait(t, held, 10*time.Second, "the publish's forward to "+a+" passing its fence and waiting")
	if b == "" {
		releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	} else {
		rig.claim(rig.mux, b, role)
	}
	rig.clock.advance(56 * time.Minute)
	release()
	var first *httptest.ResponseRecorder
	select {
	case first = <-answered:
	case <-time.After(2 * time.Minute):
		t.Fatal("the held publish was not answered within 2 minutes of its release")
	}
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout ||
		failure.Reason != string(sendDeliveryFailed) || failure.Holder != a || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the held publish answered %d %s, want 504 delivery_failed naming %s and %q: the row withdraws nothing", first.Code, first.Body.String(), a, roles.ErrForwardStoredTooLate)
	}
	forward := rig.awaitStored(contracts.LegacyAgentSubject(a), failure.EventID, "the withdrawn forward on "+a+"'s own subject")
	if marks := withdrawalMarks(t, rig, role, failure.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1: the row withdraws nothing", marks, failure.EventID)
	}
	return lateWithdrawal{body: string(body), eventID: failure.EventID, seq: forward.seq}
}

// withdrawalMarks is how many withdrawal marks of eventID role's kept lane holds (isWithdrawnFrame).
func withdrawalMarks(t *testing.T, rig *crashRig, role, eventID string) int {
	t.Helper()
	marks := 0
	for next := uint64(1); ; {
		stored, err := rig.harness.client.NextStoredMessage(t.Context(), bus.KeptRoleSubject(role), next)
		if err != nil {
			return marks
		}
		next = stored.Sequence + 1
		if frame, err := readRoleFrame(stored.Data); err == nil {
			if item := frame.envelope(); item.EventID == eventID && isWithdrawnFrame(item, stored.MsgID, role) {
				marks++
			}
		}
	}
}

// comeBack has a, which held role through the listener that is gone, register through the rig's
// own listener and take the role back, and returns its stand-in. Its relay meets the withdrawn
// forward while another session, or none, holds the role: it copies the frame to the kept lane,
// which the stream answers a duplicate of the mark, and acknowledges it, so a receives nothing of
// it. Only then does a claim the role.
func comeBack(t *testing.T, rig *crashRig, a, role, message string, withdrawn lateWithdrawal) *sessionStandIn {
	t.Helper()
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	awaitAcked(t, rig.consumers, a, withdrawn.seq)
	if got := framesOf(crashDrain(back, time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the withdrawn forward %d times from its own subject, want none: the row loses nothing to retry for", a, len(got))
	}
	rig.claim(rig.mux, a, role)
	return back
}

// framesOf is the frames of got that carry message.
func framesOf(got []relayedFrame, message string) []relayedFrame {
	var of []relayedFrame
	for _, frame := range got {
		if frame.item.PayloadSummary == message {
			of = append(of, frame)
		}
	}
	return of
}

// lateRetryOn says which listener a row's retry goes to.
type lateRetryOn int

const (
	// retryOnTheSameListener: the listener that withdrew the forward.
	retryOnTheSameListener lateRetryOn = iota
	// retryOnTheListenerStartedAgain: that listener started again, which remembers nothing.
	retryOnTheListenerStartedAgain
	// retryOnAnotherListener: another listener of the deployment.
	retryOnAnotherListener
)

// R24's scenario. A holds the role; the publish route's forward to A is stored past its fence
// while the role has moved, and withdrawn (withdrawLateForwardTo). Each row then retries the
// publish under the same key, and the message reaches the role's current holder exactly once,
// answered 200 naming that holder and the copy it receives; no row answers 200 with no delivery.
//
//   - (1) The role moved from A to B: the retry resolves B and forwards under B's own subject. It
//     is a preservation row, and passes before this change too.
//   - (2) The role moved from A to B and back to A. A's relay acknowledged the withdrawn frame
//     while B held the role (comeBack), so no session will read it. The retry resolves A, and the
//     stream answers its forward a duplicate of that frame. The route reads the frame's mark on the
//     kept lane and forwards the frame again under an id past it, so A receives it. Before this
//     change the duplicate was answered 200, and A never received the message.
//   - (3) No session held the role when the forward was withdrawn, and A holds it again at the
//     retry.
//   - (4) Row (2)'s case, the retry on the listener that withdrew the forward, started again: the
//     route reads the stream, which kept the mark, and nothing it remembered.
//   - (5) Row (2)'s case, the retry on another listener.
//   - (6) Row (2)'s case, the retry more than an hour after the withdrawal by the route's clock,
//     past the mark's hour on the kept lane, while the stream still holds the mark.
//
// The control is legion's main before this change: rows (2) to (6) answer the retry 200 while
// nobody receives the message, and row (1) passes.
func TestARetryOfAWithdrawnLateForwardReachesTheRolesHolderOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// noHolder withdraws the forward while no session holds the role, where every other row's
		// role is with B.
		noHolder bool
		// back has A come back and take the role before the retry (comeBack).
		back    bool
		retryOn lateRetryOn
		// later moves the route's clock this far past the withdrawal before the retry.
		later time.Duration
	}{
		{name: "(1) the role moved from A to B"},
		{name: "(2) the role moved from A to B and back to A", back: true},
		{name: "(3) no session held the role at the withdrawal, and A holds it again", noHolder: true, back: true},
		{name: "(4) as (2), the retry on the withdrawing listener started again", back: true, retryOn: retryOnTheListenerStartedAgain},
		{name: "(5) as (2), the retry on another listener", back: true, retryOn: retryOnAnotherListener},
		{name: "(6) as (2), the retry more than an hour after the withdrawal", back: true, later: roleKeepWindow + time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, listenerURL := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_a", "ses_lateretry_b", "lateretry"
			const message = "a publish whose late forward was withdrawn"
			var toB *sessionStandIn
			holderB := ""
			if !row.noHolder {
				toB = rig.relayed(b, answerDone)
				holderB = b
			}
			withdrawn := withdrawLateForwardTo(t, rig, a, holderB, role, message)
			holder, toHolder := b, toB
			if row.back {
				holder, toHolder = a, comeBack(t, rig, a, role, message, withdrawn)
			}
			routes := rig.mux
			switch row.retryOn {
			case retryOnTheListenerStartedAgain:
				routes = rig.routesOf(listenerURL, lateForwardMachine)
			case retryOnAnotherListener:
				routes = rig.routesOf(listenerURL, "another-machine")
			}
			rig.clock.advance(row.later)

			retry := rig.send(routes, http.MethodPost, "/v1/messages/publish", withdrawn.body)
			var answer listenerwire.PublishResponse
			if err := json.Unmarshal(retry.Body.Bytes(), &answer); err != nil || retry.Code != http.StatusOK || answer.Holder != holder {
				t.Fatalf("the retry answered %d %s, want 200 naming the holder %s", retry.Code, retry.Body.String(), holder)
			}
			got := framesOf(crashDrain(toHolder, 3*time.Second), message)
			if len(got) != 1 {
				t.Fatalf("the role's holder %s received the message %d times after the retry answered 200, want exactly once", holder, len(got))
			}
			if got[0].item.EventID != answer.EventID {
				t.Fatalf("%s received event %s, and the retry's 200 names event %s", holder, got[0].item.EventID, answer.EventID)
			}
			if row.back && toB != nil {
				if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
					t.Fatalf("%s, which no longer holds the role, received the message %d times", b, len(extra))
				}
			}
		})
	}
}

// A takes the role back before its relay reads the withdrawn frame, so its own consumer still
// holds that frame when the retry comes. The retry forwards the frame again past it, with the
// frame's own event id (pastWithdrawn), and once A's relay runs, A is sent every frame of the
// message under that one event id, the one the retry's 200 names, which A's host shows once. The
// control is legion's main before this change, where A is sent the withdrawn frame alone, under
// the same event id: the row holds at both.
func TestAForwardPastAWithdrawnFrameKeepsTheFramesEventID(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_unread_a", "ses_lateretry_unread_b", "lateretry-unread"
	const message = "a withdrawn forward its holder still holds unread"
	rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	rig.claim(rig.away, a, role)

	retry := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(retry.Body.Bytes(), &answer); err != nil || retry.Code != http.StatusOK || answer.Holder != a {
		t.Fatalf("the retry answered %d %s, want 200 naming the holder %s", retry.Code, retry.Body.String(), a)
	}
	if answer.EventID != withdrawn.eventID {
		t.Fatalf("the retry's 200 names event %s, want the withdrawn forward's, %s", answer.EventID, withdrawn.eventID)
	}
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	got := framesOf(crashAwaitEvents(t, back, []string{withdrawn.eventID}, nil, a+", from its own consumer"), message)
	got = append(got, framesOf(crashDrain(back, 3*time.Second), message)...)
	t.Logf("%s was sent the message %d times", a, len(got))
	for _, frame := range got {
		if frame.item.EventID != withdrawn.eventID {
			t.Fatalf("%s was sent the message under event %s, want only %s, which its host shows once", a, frame.item.EventID, withdrawn.eventID)
		}
	}
}
