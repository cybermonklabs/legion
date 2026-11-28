package main

// A late forward the publish route withdrew (withdrawLateForward) is never answered 200, and the
// sender's retry under the same key reaches the role's current holder: after the role came back
// to the withdrawn forward's holder, after a listener restart, on another listener, and more than
// an hour after the withdrawal, for as long as the stream keeps the withdrawal mark's id. The rows
// run on a listener whose NATS user holds natsgrant.Listener's grant exactly, as a hub renders it
// (lateForwardHub), so what the route reads to find a withdrawal needs no grant beyond it.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: listener, password: listener, permissions: %s },\n    { user: sessions, password: sessions }\n  ]\n}\n",
		grantPermissions(natsgrant.Listener(machine)))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return asUser(t, uri, "listener"), asUser(t, uri, "sessions")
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

// depsOn is another listener of the rig's deployment over the server url names, connected as the
// user it carries, as machine: a connection, caches, a session delivery and a route record of its
// own, on the row's clock and with the rig's takeover seams. Its takeover grant's answer is its
// own session delivery's, as main.go wires it.
func (rig *crashRig) depsOn(url, machine string) *listenerDeps {
	rig.t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		rig.t.Fatalf("connect listener %s: %v", machine, err)
	}
	rig.t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(rig.t, client)
	cfg := harness.config
	cfg.now = rig.clock.Now
	cfg.machineID = machine
	cfg.takeoverFaults = rig.harness.config.takeoverFaults
	delivery, err := connectSessionDelivery([]string{url}, 0, client, cfg.logger)
	if err != nil {
		rig.t.Fatalf("open listener %s's session delivery: %v", machine, err)
	}
	rig.t.Cleanup(delivery.close)
	cfg.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	cfg = wireTestRoleForwarder(rig.t, cfg)
	return &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions,
		consumers: delivery, delivery: &cfg, confirmed: newConfirmedRecord(rig.t)}
}

// routesOf is the /v1 routes of another listener over the server listenerURL names, as machine
// (depsOn). One under the rig's own machine id is the rig's listener started again, which
// remembers nothing the rig's routes did; one under another is another listener of the deployment.
func (rig *crashRig) routesOf(listenerURL, machine string) *http.ServeMux {
	rig.t.Helper()
	deps := rig.depsOn(listenerURL, machine)
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, machine, deps.delivery.logger)
	return routes
}

// keyedRoleMessage is the body of roleMessage under an idempotency key of its own, which a row's
// retry sends again, so the retry is the same message under the same key.
func keyedRoleMessage(t *testing.T, role, sender, message string) string {
	t.Helper()
	fields := roleMessage(role, sender, message)
	fields["idempotency_key"] = uuid.NewString()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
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
	body := keyedRoleMessage(t, role, crashSender, message)
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	if b == "" {
		releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	} else {
		rig.claim(rig.mux, b, role)
	}
	// The claim's own handover reads a's subject; once it has ended, nothing copies the forward
	// before its withdrawal mark lands, so the mark lands first in every row.
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the held publish's answer once its forward was released", answered)
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout ||
		failure.Reason != string(sendDeliveryFailed) || failure.Holder != a || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the held publish answered %d %s, want 504 delivery_failed naming %s and %q: the row withdraws nothing", first.Code, first.Body.String(), a, roles.ErrForwardStoredTooLate)
	}
	forward := rig.awaitStored(contracts.LegacyAgentSubject(a), failure.EventID, "the withdrawn forward on "+a+"'s own subject")
	if marks := withdrawalMarks(t, rig, role, failure.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1: the row withdraws nothing", marks, failure.EventID)
	}
	return lateWithdrawal{body: body, eventID: failure.EventID, seq: forward.seq}
}

// withdrawalMarks is how many withdrawal marks of eventID role's kept lane holds (isWithdrawnFrame),
// of every event where eventID is empty.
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
			if item := frame.envelope(); (eventID == "" || item.EventID == eventID) && isWithdrawnFrame(item, stored.MsgID, role) {
				marks++
			}
		}
	}
}

// comeBack has a, which held role through the listener that is gone, register through the rig's
// own listener, and returns its stand-in. Its relay meets the forward at seq while another
// session, or none, holds the role: it copies the frame to the kept lane, which the stream answers
// a duplicate of the mark or the copy already there, and acknowledges it, so a receives nothing of
// it. Only then does a claim the role, unless claim is false.
func comeBack(t *testing.T, rig *crashRig, a, role, message string, seq uint64, claim bool) *sessionStandIn {
	t.Helper()
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	awaitAcked(t, rig.consumers, a, seq)
	if got := framesOf(crashDrain(back, time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the forward %d times from its own subject, want none: the row loses nothing to retry for", a, len(got))
	}
	if claim {
		rig.claim(rig.mux, a, role)
	}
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

// heardOnce waits for standIn to receive eventID's frame of message, then for quiet, and fails
// t unless it received message exactly once, under eventID.
func heardOnce(t *testing.T, standIn *sessionStandIn, who, message, eventID string) {
	t.Helper()
	got := framesOf(crashAwaitEvents(t, standIn, []string{eventID}, nil, who), message)
	got = append(got, framesOf(crashDrain(standIn, 2*time.Second), message)...)
	if len(got) != 1 || got[0].item.EventID != eventID {
		events := make([]string, len(got))
		for i, frame := range got {
			events[i] = frame.item.EventID
		}
		t.Fatalf("%s received the message under %v, want exactly once, under %s", who, events, eventID)
	}
}

// requireAnswered fails t unless recorder is a 200 naming holder, and returns its answer.
func requireAnswered(t *testing.T, what string, recorder *httptest.ResponseRecorder, holder string) listenerwire.PublishResponse {
	t.Helper()
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || answer.Holder != holder {
		t.Fatalf("%s answered %d %s, want 200 naming the holder %s", what, recorder.Code, recorder.Body.String(), holder)
	}
	return answer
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
// In rows (2) to (6) a second retry, on a listener started for it, is answered 200 for the same
// copy and stores nothing more on A's subject: the id past the withdrawn frame is the same on
// every listener. The control is legion's main before this change: rows (2) to (6) answer the
// retry 200 while nobody receives the message, and row (1) passes.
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
				holder, toHolder = a, comeBack(t, rig, a, role, message, withdrawn.seq, true)
			}
			routes := rig.mux
			switch row.retryOn {
			case retryOnTheListenerStartedAgain:
				routes = rig.routesOf(listenerURL, lateForwardMachine)
			case retryOnAnotherListener:
				routes = rig.routesOf(listenerURL, "another-machine")
			}
			rig.clock.advance(row.later)

			answer := requireAnswered(t, "the retry", rig.send(routes, http.MethodPost, "/v1/messages/publish", withdrawn.body), holder)
			heardOnce(t, toHolder, holder, message, answer.EventID)
			if toB != nil && holder != b {
				if extra := framesOf(crashDrain(toB, time.Second), message); len(extra) != 0 {
					t.Fatalf("%s, which no longer holds the role, received the message %d times", b, len(extra))
				}
			}
			if !row.back {
				return
			}
			agent := contracts.LegacyAgentSubject(a)
			stored := copiesOf(rig.stored(agent), answer.EventID)
			again := requireAnswered(t, "a second retry on a listener started for it",
				rig.send(rig.routesOf(listenerURL, "a-third-machine"), http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
			if again.EventID != answer.EventID {
				t.Fatalf("the second retry's 200 names event %s, the first's %s", again.EventID, answer.EventID)
			}
			if got := copiesOf(rig.stored(agent), answer.EventID); got != stored {
				t.Fatalf("%s's subject holds %d forwards of %s after the second retry, %d before it: the id past the withdrawn frame differs between listeners", a, got, answer.EventID, stored)
			}
			if extra := framesOf(crashDrain(toHolder, time.Second), message); len(extra) != 0 {
				t.Fatalf("%s received the message %d more times after the second retry", a, len(extra))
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

	answer := requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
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

// A late forward a takeover copied before its withdrawal mark landed stands: the copy reached B,
// which held the role, and the send was answered 200 (withdrawLateForward). A then comes back and
// takes the role back, and the sender's retry, on another listener, meets that frame as a
// duplicate whose takeover-copy id names the copy, not a mark: it is answered 200 for the frame
// the stream holds and forwards nothing past it, so neither A nor B is handed the message again.
// It is a preservation row: legion's main answers the retry the same way.
func TestARetryOfALateForwardATakeoverCopiedFirstForwardsNothingMore(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_copied_a", "ses_lateretry_copied_b", "lateretry-copied"
	const message = "a late forward a takeover copied first"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeWithdraw: func(r string, _ uint64) {
		if r == role {
			rig.sweep(rig.cfg(), role)
		}
	}})
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := requireAnswered(t, "the held publish, whose forward a takeover copied first",
		testwait.Receive(t, "the held publish's answer once its forward was released", answered), a)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	heardOnce(t, toB, b+", from the takeover's copy", message, first.EventID)
	agent := contracts.LegacyAgentSubject(a)
	back := comeBack(t, rig, a, role, message, rig.awaitStored(agent, first.EventID, "the late forward on "+a+"'s own subject").seq, true)

	retry := requireAnswered(t, "the retry", rig.send(rig.routesOf(listenerURL, "another-machine"), http.MethodPost, "/v1/messages/publish", body), a)
	if retry.EventID != first.EventID {
		t.Fatalf("the retry's 200 names event %s, the copied forward's is %s", retry.EventID, first.EventID)
	}
	if got := copiesOf(rig.stored(agent), first.EventID); got != 1 {
		t.Fatalf("%s's subject holds %d forwards of %s after the retry, want the one the takeover copied", a, got, first.EventID)
	}
	if got := framesOf(crashDrain(back, 2*time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d times, want none: B had it from the copy", a, len(got))
	}
	if got := framesOf(crashDrain(toB, time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d more times after the retry", b, len(got))
	}
}

// A forward past a withdrawn frame can itself be withdrawn: here B takes the role after A received
// the first retry's forward, and that forward's withdrawal mark is stored as the send that stored
// it would store one had the stream stored it late (withdrawLateForward). A takes the role back,
// and a retry on another listener meets the first frame, goes past it, meets the second, and goes
// past that too, under the next id of the chain (withdrawnForwardMsgID): A is handed one forward
// more, under the frame's event id. A retry on yet another listener goes along the same chain to
// that forward and stores nothing more.
func TestARetryForwardsPastEachWithdrawnFrameOfItsChain(t *testing.T) {
	t.Parallel()
	rig, listenerURL := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_chain_a", "ses_lateretry_chain_b", "lateretry-chain"
	const message = "a message whose forward past its withdrawn frame is withdrawn too"
	rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	first := requireAnswered(t, "the first retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	got := framesOf(crashAwaitEvents(t, back, []string{first.EventID}, nil, a+", from the first retry"), message)
	if len(got) != 1 {
		t.Fatalf("%s received the first retry's forward %d times, want once", a, len(got))
	}
	awaitAcked(t, rig.consumers, a, got[0].seq)

	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	agent := contracts.LegacyAgentSubject(a)
	var past contracts.Envelope
	for _, held := range rig.stored(agent) {
		if held.seq == got[0].seq {
			past = held.item
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if withdrawn, err := withdrawLateForward(ctx, rig.cfg(), role, a, past, got[0].seq); err != nil || !withdrawn {
		t.Fatalf("the forward past the first withdrawn frame was withdrawn %v (%v), want its mark stored", withdrawn, err)
	}
	rig.claim(rig.mux, a, role)

	second := requireAnswered(t, "a retry on another listener", rig.send(rig.routesOf(listenerURL, "another-machine"), http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	heardOnce(t, back, a+", past the second withdrawn frame", message, withdrawn.eventID)
	if second.EventID != withdrawn.eventID {
		t.Fatalf("the retry's 200 names event %s, want the frame's, %s", second.EventID, withdrawn.eventID)
	}
	if n := copiesOf(rig.stored(agent), withdrawn.eventID); n != 3 {
		t.Fatalf("%s's subject holds %d forwards of %s, want 3: the withdrawn one, the one past it, and the one past that", a, n, withdrawn.eventID)
	}
	requireAnswered(t, "a retry on yet another listener", rig.send(rig.routesOf(listenerURL, "a-third-machine"), http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	if n := copiesOf(rig.stored(agent), withdrawn.eventID); n != 3 {
		t.Fatalf("%s's subject holds %d forwards of %s after the last retry, want still 3", a, n, withdrawn.eventID)
	}
}

// A publish key names no role (the publish route's key is the idempotency key alone), so a sender
// that sends to a second role under the key of a first one meets the first role's forward on the
// holder's subject. Here the first role's forward to A was withdrawn and A's relay acknowledged it
// while B held that role; A holds the second role. The publish to the second role meets that frame
// as a duplicate, reads the mark on the first role's kept lane - the role the frame names - and
// forwards the frame past it. A's relay copies it to the first role's kept lane, since B holds
// that role, and B receives the message once; A receives nothing. Read on the second role's lane,
// the mark would not be found, the publish answered 200, and nobody would receive the message.
func TestAKeyReusedForAnotherRoleMeetsTheFirstRolesWithdrawnFrame(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role, other = "ses_lateretry_reuse_a", "ses_lateretry_reuse_b", "lateretry-reuse", "lateretry-reuse-other"
	const message = "a key a sender reused for another role"
	toB := rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, false)
	rig.claim(rig.mux, a, other)
	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + other
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	answer := requireAnswered(t, "the publish to the second role", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)), a)
	if answer.EventID != withdrawn.eventID {
		t.Fatalf("the publish to the second role names event %s, want the first role's frame's, %s", answer.EventID, withdrawn.eventID)
	}
	heardOnce(t, toB, b+", which holds the first role", message, withdrawn.eventID)
	if got := framesOf(crashDrain(back, time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d times, want none: the frame is the first role's, which B holds", a, len(got))
	}
}

// What a duplicate costs: the route reads the frame back, then the frame's kept lane from its
// sequence to the lane's end, one stored-message read per message there and one more that finds
// none. Here the lane holds 60 copies stored after the frame, an hour of copies at one a minute,
// and a retry that meets the frame as a duplicate makes 61 reads of the kept lane and 1 of the
// holder's subject, which the row counts on the wire and logs with their time.
func TestADuplicateReadsTheKeptLaneOnceForEachCopyAfterItsFrame(t *testing.T) {
	t.Parallel()
	const copies = 60
	rig, _ := newLateForwardRig(t)
	const a, role = "ses_lateretry_cost_a", "lateretry-cost"
	const message = "a message whose retry meets its forward as a duplicate"
	rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	first := requireAnswered(t, "the first publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
	lane := bus.KeptRoleSubject(role)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for i := range copies {
		item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "a kept copy "+strconv.Itoa(i))
		if err := rig.harness.client.PublishStoredAs(ctx, lane, item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
			t.Fatalf("store kept copy %d: %v", i, err)
		}
	}
	var laneReads, frameReads atomic.Int64
	agent := strconv.Quote(contracts.LegacyAgentSubject(a))
	quotedLane := strconv.Quote(lane)
	sub, err := rig.lane.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		switch {
		case strings.Contains(string(msg.Data), quotedLane):
			laneReads.Add(1)
		case strings.Contains(string(msg.Data), agent):
			frameReads.Add(1)
		}
	})
	if err != nil {
		t.Fatalf("watch the stored-message reads: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	retry := requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
	took := time.Since(started)
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}
	if retry.EventID != first.EventID {
		t.Fatalf("the retry names event %s, the first publish's is %s", retry.EventID, first.EventID)
	}
	t.Logf("a duplicate with %d kept copies after its frame made %d reads of the kept lane and %d of the holder's subject, answered in %s",
		copies, laneReads.Load(), frameReads.Load(), took)
	if laneReads.Load() != copies+1 || frameReads.Load() != 1 {
		t.Fatalf("the duplicate made %d reads of the kept lane and %d of the holder's subject, want %d and 1", laneReads.Load(), frameReads.Load(), copies+1)
	}
}
