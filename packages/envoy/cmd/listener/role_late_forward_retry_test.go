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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

// depsOn is another listener of the deployment over the server url names, connected as the
// user it carries, as machine: a connection, caches, a session delivery and a route record of its
// own, on the row's clock and with the rig's takeover seams. Its takeover grant's answer is its
// own session delivery's, as main.go wires it. The rig records no store of its forwards, so the
// listener reads the stream's own time for each (crashRig.storedAt).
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
// (listenerOn).
func (rig *crashRig) routesOf(listenerURL, machine string) *http.ServeMux {
	rig.t.Helper()
	_, routes := rig.listenerOn(listenerURL, machine)
	return routes
}

// listenerOn is another listener over the server listenerURL names, as machine (depsOn), and its
// /v1 routes. One under the rig's own machine id is the rig's listener started again, which
// remembers nothing the rig's routes did; one under another is another listener of the deployment.
func (rig *crashRig) listenerOn(listenerURL, machine string) (*listenerDeps, *http.ServeMux) {
	rig.t.Helper()
	deps := rig.depsOn(listenerURL, machine)
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, machine, deps.delivery.logger)
	return deps, routes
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

// A holds the role; the publish route's forward to A is stored past its fence while the role has
// moved, and withdrawn (withdrawLateForwardTo). Each row then retries the publish under the same
// key, and the message reaches the role's current holder exactly once, answered 200 naming that
// holder and the copy it receives; no row answers 200 with no delivery.
//
//   - (1) The role moved from A to B: the retry resolves B and forwards under B's own subject.
//   - (2) The role moved from A to B and back to A. A's relay acknowledged the withdrawn frame
//     while B held the role (comeBack), so no session will read it. The retry resolves A, and the
//     stream answers its forward a duplicate of that frame, which the stream stored late. The
//     route publishes the frame's takeover copy to the kept lane, which meets the frame's mark,
//     and forwards the frame again under an id past it, so A receives it.
//   - (3) No session held the role when the forward was withdrawn, and A holds it again at the
//     retry.
//   - (4) Row (2)'s case, the retry on the listener that withdrew the forward, started again: the
//     route reads the stream, which kept the mark, and nothing it remembered.
//   - (5) Row (2)'s case, the retry on another listener.
//   - (6) Row (2)'s case, the retry more than an hour after the withdrawal by the route's clock,
//     past the mark's hour on the kept lane, while the stream still holds the mark.
//
// In rows (2) to (6) a second retry, on a listener started for it, is answered 200 for the same
// frame and stores nothing more under an id past the withdrawn frame, an id every listener derives
// alike. The forward past the frame carries the frame's issued_at, so where the stream stored it
// late for that issued_at (frameStoredLate: here, where the rig's own listener stored it with the
// row's clock ahead), the second retry meets it as a duplicate of a late frame and stores its
// takeover copy, which stands: the lane's handover hands A the message once more at most, under
// the same event id, which A's host shows once.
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
			past := pastForwards(t, rig, agent)
			if past != 1 {
				t.Fatalf("%s's subject holds %d forwards past a withdrawn frame after the retry, want 1", a, past)
			}
			third, thirdRoutes := rig.listenerOn(listenerURL, "a-third-machine")
			again := requireAnswered(t, "a second retry on a listener started for it",
				rig.send(thirdRoutes, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
			if again.EventID != answer.EventID {
				t.Fatalf("the second retry's 200 names event %s, the first's %s", again.EventID, answer.EventID)
			}
			if got := pastForwards(t, rig, agent); got != past {
				t.Fatalf("%s's subject holds %d forwards past a withdrawn frame after the second retry, %d before it: the id past the withdrawn frame differs between listeners", a, got, past)
			}
			rig.idle(*third.delivery, role)
			extra := framesOf(crashDrain(toHolder, 2*time.Second), message)
			t.Logf("after the second retry %s received the message %d more times", a, len(extra))
			if len(extra) > 1 || (len(extra) == 1 && extra[0].item.EventID != answer.EventID) {
				t.Fatalf("%s received the message under %v after the second retry, want at most once more, under %s", a, frameEvents(extra), answer.EventID)
			}
		})
	}
}

// A takes the role back before its relay reads the withdrawn frame, so its own consumer still
// holds that frame when the retry comes. The retry forwards the frame again past it, with the
// frame's own event id (pastWithdrawn), and once A's relay runs, A is sent every frame of the
// message under that one event id, the one the retry's 200 names, which A's host shows once.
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
// duplicate of a late frame: the frame's takeover copy it publishes meets the copy already on the
// kept lane, not a mark, so it is answered 200 for the frame the stream holds and forwards nothing
// past it, and neither A nor B is handed the message again.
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
// as a duplicate, finds its mark on the first role's kept lane - the role the frame names - and
// forwards the frame past it. A's relay copies it to the first role's kept lane, since B holds
// that role, and B receives the message once; A receives nothing. The 200 names the frame's event
// and no holder: the frame is the first role's, whose holder the publish did not resolve.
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

	answer := requireAnswered(t, "the publish to the second role", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)), "")
	if answer.EventID != withdrawn.eventID || answer.HolderState != "" {
		t.Fatalf("the publish to the second role names event %s and holder state %q, want the first role's frame's event, %s, and no holder", answer.EventID, answer.HolderState, withdrawn.eventID)
	}
	heardOnce(t, toB, b+", which holds the first role", message, withdrawn.eventID)
	if got := framesOf(crashDrain(back, time.Second), message); len(got) != 0 {
		t.Fatalf("%s received the message %d times, want none: the frame is the first role's, which B holds", a, len(got))
	}
}

// What a duplicate costs. A duplicate of a frame the stream stored promptly - a retry of a publish
// answered 200 - reads that frame back once and nothing of the kept lane, at any age, however many
// copies the lane holds: here 60, an hour of copies at one a minute, at once, 59 minutes later and
// 61 minutes after the frame. A duplicate of a frame the stream stored late - a retry that meets a
// withdrawn frame (withdrawLateForwardTo) - publishes the frame's takeover copy to the kept lane
// once and reads at most one message there, the one the copy's duplicate verdict names. The row
// counts each on the wire and logs the counts with their time.
func TestWhatADuplicateReadsOfTheKeptLane(t *testing.T) {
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
	rig.idle(rig.cfg(), role)

	for _, phase := range []struct {
		what string
		// later moves the listener's clock this far before the retry.
		later     time.Duration
		laneReads int64
	}{
		{what: "a duplicate of a frame stored promptly, at once"},
		{what: "a duplicate of a frame stored promptly, 59 minutes later", later: 59 * time.Minute},
		{what: "a duplicate of a frame stored promptly, 61 minutes after it", later: 2 * time.Minute},
	} {
		rig.clock.advance(phase.later)
		cost := watchSendCost(t, rig, role, a)
		started := time.Now()
		retry := requireAnswered(t, phase.what, rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), a)
		took := time.Since(started)
		frameReads, laneReads, lanePublishes := cost.counts(t, rig)
		if retry.EventID != first.EventID {
			t.Fatalf("%s names event %s, the first publish's is %s", phase.what, retry.EventID, first.EventID)
		}
		t.Logf("%s, with %d kept copies on the lane, made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, answered in %s",
			phase.what, copies, frameReads, laneReads, lanePublishes, took)
		if frameReads != 1 || laneReads != phase.laneReads || lanePublishes != 0 {
			t.Fatalf("%s made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, want 1, %d and 0",
				phase.what, frameReads, laneReads, lanePublishes, phase.laneReads)
		}
	}

	const lateA, lateB, lateRole = "ses_lateretry_cost_late_a", "ses_lateretry_cost_late_b", "lateretry-cost-late"
	const lateMessage = "a message whose retry meets its withdrawn frame as a duplicate"
	rig.relayed(lateB, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, lateA, lateB, lateRole, lateMessage)
	back := comeBack(t, rig, lateA, lateRole, lateMessage, withdrawn.seq, true)
	rig.idle(rig.cfg(), lateRole)

	late := watchSendCost(t, rig, lateRole, lateA)
	started := time.Now()
	answer := requireAnswered(t, "the retry of the withdrawn forward", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), lateA)
	took := time.Since(started)
	frameReads, laneReads, lanePublishes := late.counts(t, rig)
	t.Logf("a duplicate of a frame stored late made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, answered in %s",
		frameReads, laneReads, lanePublishes, took)
	if frameReads != 1 || laneReads > 1 || lanePublishes != 1 {
		t.Fatalf("the duplicate of a frame stored late made %d reads of the holder's subject, %d reads of the kept lane and %d publishes on it, want 1, at most 1 and 1", frameReads, laneReads, lanePublishes)
	}
	heardOnce(t, back, lateA, lateMessage, answer.EventID)
}

// sendCost counts what the listener asks of the stream on the wire while a row watches: its
// stored-message reads of a holder's agent subject and of a role's kept lane, and its publishes on
// that lane.
type sendCost struct {
	frameReads, laneReads, lanePublishes atomic.Int64
}

// watchSendCost starts counting, as a session's connection, the stored-message reads of holder's
// agent subject and of role's kept lane, which name the subject in their request
// (bus.Client.NextStoredMessage), and the publishes on that lane, until the row ends.
func watchSendCost(t *testing.T, rig *crashRig, role, holder string) *sendCost {
	t.Helper()
	cost := &sendCost{}
	agent := strconv.Quote(contracts.LegacyAgentSubject(holder))
	lane := bus.KeptRoleSubject(role)
	quotedLane := strconv.Quote(lane)
	reads, err := rig.lane.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		switch {
		case strings.Contains(string(msg.Data), quotedLane):
			cost.laneReads.Add(1)
		case strings.Contains(string(msg.Data), agent):
			cost.frameReads.Add(1)
		}
	})
	if err != nil {
		t.Fatalf("watch the stored-message reads: %v", err)
	}
	t.Cleanup(func() { _ = reads.Unsubscribe() })
	publishes, err := rig.lane.Subscribe(lane, func(*natsgo.Msg) { cost.lanePublishes.Add(1) })
	if err != nil {
		t.Fatalf("watch the publishes on %s: %v", lane, err)
	}
	t.Cleanup(func() { _ = publishes.Unsubscribe() })
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}
	return cost
}

// counts is what the watch counted, once every message sent before it has reached it.
func (c *sendCost) counts(t *testing.T, rig *crashRig) (frameReads, laneReads, lanePublishes int64) {
	t.Helper()
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}
	return c.frameReads.Load(), c.laneReads.Load(), c.lanePublishes.Load()
}

// pastForwards is how many messages the stream holds on subject under a Nats-Msg-Id past a
// withdrawn frame (withdrawnForwardMsgID).
func pastForwards(t *testing.T, rig *crashRig, subject string) int {
	t.Helper()
	forwards := 0
	for next := uint64(1); ; {
		stored, err := rig.harness.client.NextStoredMessage(t.Context(), subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return forwards
		}
		if err != nil {
			t.Fatalf("read %s from sequence %d: %v", subject, next, err)
		}
		next = stored.Sequence + 1
		if strings.Contains(stored.MsgID, withdrawnFrameMark) {
			forwards++
		}
	}
}

// A late send that meets, as a duplicate, a frame another request stored in time withdraws
// nothing. The first publish's forward to A waits past its fence (holdForward) while another
// request stores a frame under the same forward id; then A hands the role back, so no session
// holds it and no takeover record copies the frame. Released, the first publish's forward meets
// that frame as a duplicate, late for its own resolution, and stores no mark: the first publish is
// answered 200 for the frame that stands. A comes back, its relay copies the frame to the kept
// lane, since no session holds the role, and B, the role's next holder, receives the message
// exactly once.
//
//   - The sender's retry, on another listener, resolves A, stores the frame and is answered 200.
//     The rig reads that listener's store on the stream's own time, which is in time for the first
//     publish's resolution.
//   - The frame is stored on the row's clock, and so late for the first publish's resolution, and
//     issued on that clock just before: the stream stored it promptly after it was issued
//     (frameStoredLate), which alone keeps the late send from withdrawing it.
func TestALateSendDoesNotWithdrawAFrameAnotherRequestStoredInTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// planted stores the frame itself, as the forward of a request the row makes up, where
		// every other row's retry stores it through another listener.
		planted bool
	}{
		{name: "the retry on another listener stores the frame"},
		{name: "a frame issued and stored on the row's clock", planted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, listenerURL := newLateForwardRig(t)
			const a, b, role = "ses_lateretry_intime_a", "ses_lateretry_intime_b", "lateretry-intime"
			const message = "a frame another request stored in time"
			rig.gone(a)
			if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
				t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
			}
			body := keyedRoleMessage(t, role, crashSender, message)
			// The retry's listener is opened first, so the first publish waits for as little as
			// the row needs, inside its own window.
			another := rig.routesOf(listenerURL, "another-machine")
			held, release := rig.holdForward(message)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
			testwait.Receive(t, "the first publish's forward to "+a+" passing its fence and waiting", held)
			rig.clock.advance(56 * time.Minute)
			var frameEvent string
			if row.planted {
				frameEvent = plantForwardOnRowClock(t, rig, a, role, body)
			} else {
				frameEvent = requireAnswered(t, "the retry on another listener", rig.send(another, http.MethodPost, "/v1/messages/publish", body), a).EventID
			}
			releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
			rig.idle(rig.cfg(), role)
			release()
			first := testwait.Receive(t, "the first publish's answer once its forward was released", answered)
			t.Logf("the first publish answered %d %s", first.Code, first.Body.String())
			if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
				t.Fatalf("the kept lane holds %d withdrawal marks, want none: the late send withdrew a frame another request stored in time", marks)
			}
			if answer := requireAnswered(t, "the first publish, whose forward met the other request's frame", first, a); answer.EventID != frameEvent {
				t.Fatalf("the first publish's 200 names event %s, want the other request's frame's, %s", answer.EventID, frameEvent)
			}

			toB := rig.relayed(b, answerDone)
			frame := rig.awaitStored(contracts.LegacyAgentSubject(a), frameEvent, "the other request's frame on "+a+"'s own subject")
			comeBack(t, rig, a, role, message, frame.seq, false)
			rig.claim(rig.mux, b, role)
			heardOnce(t, toB, b, message, frameEvent)
		})
	}
}

// plantForwardOnRowClock stores on a's own subject the forward a request of body's message and
// key would store, issued now on the row's clock, under the forward id of that key, and has the
// rig read the stream's time of it on the row's clock too (crashRig.storedAt), as the rig does for
// a forward of its own listener. It returns the forward's event id.
func plantForwardOnRowClock(t *testing.T, rig *crashRig, a, role, body string) string {
	t.Helper()
	var fields struct {
		Message        string `json:"message"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, fields.Message)
	item.SourceSession = crashSender
	item.DedupeKey = roleForwardDedupePrefix + bus.PublishDedupePrefix + fields.IdempotencyKey
	item.IssuedAt = rig.clock.Now().UnixMilli()
	subject := contracts.LegacyAgentSubject(a)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ack, err := rig.harness.client.PublishStoredAck(ctx, subject, item, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil || ack.Duplicate {
		t.Fatalf("store the forward of another request on %s: %+v, %v; want it stored", subject, ack, err)
	}
	rig.storeOffsets.Store(ack.Sequence, rig.clock.Now().Sub(time.Now()))
	return item.EventID
}

// A retry kept for the role's next holder is drained into its withdrawn frame: the late forward
// to A was withdrawn while no session held the role, and the sender's retry, which finds no live
// holder, is kept on the kept lane and answered 202. A comes back - its relay copies the withdrawn
// frame, which meets the mark - and takes the role, and the kept lane's drain forwards the kept
// retry under the forward id of its key, which the stream holds the withdrawn frame under. The
// drain reads that frame back, finds its mark through the frame's takeover copy, and forwards the
// frame past it (forwardPastLateFrame), so A receives the message once, under the frame's event
// id.
func TestAKeptRetryDrainedIntoAWithdrawnFrameReachesTheHolder(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, role = "ses_lateretry_kept_a", "lateretry-kept"
	const message = "a kept retry whose forward id a withdrawn frame holds"
	withdrawn := withdrawLateForwardTo(t, rig, a, "", role, message)
	kept := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body)
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(kept.Body.Bytes(), &answer); err != nil || kept.Code != http.StatusAccepted || !answer.Kept {
		t.Fatalf("the retry, with no live holder, answered %d %s, want 202 kept", kept.Code, kept.Body.String())
	}
	rig.idle(rig.cfg(), role)

	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	heardOnce(t, back, a, message, withdrawn.eventID)
	if n := pastForwards(t, rig, contracts.LegacyAgentSubject(a)); n != 1 {
		t.Fatalf("%s's subject holds %d forwards past the withdrawn frame, want the drain's one", a, n)
	}
}

// Two late sends of one message meet one frame: the first stores it past its fence, withdraws it
// and is answered 504; the second, held as long, meets it as a duplicate, late for its own
// resolution too. A send withdraws only a frame it stored (answeredLateForward), so the second
// stores no mark: it settles the frame through its takeover copy, which meets the first's mark,
// forwards the frame past it to B, which holds the role now, and is answered 200 for that forward,
// naming B and the frame's event id. B receives the message once, and the kept lane holds the one
// mark.
func TestASecondLateSendOfOneFrameForwardsPastItsWithdrawal(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_twice_a", "ses_lateretry_twice_b", "lateretry-twice"
	const message = "a frame two late sends meet"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)

	// The first two forwards of the message each wait at a gate of their own, in the order they
	// arrive; every later one passes.
	arrived := make(chan int, 2)
	gates := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var opened [2]sync.Once
	open := func(i int) { opened[i].Do(func() { close(gates[i]) }) }
	t.Cleanup(func() { open(0); open(1) })
	var forwards atomic.Int32
	hold := func(item contracts.Envelope) {
		if item.PayloadSummary != message {
			return
		}
		if i := int(forwards.Add(1)) - 1; i < len(gates) {
			arrived <- i
			<-gates[i]
		}
	}
	rig.hold.Store(&hold)

	firstAnswered, secondAnswered := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { firstAnswered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the first send's forward to "+a+" waiting", arrived)
	go func() { secondAnswered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the second send's forward to "+a+" waiting", arrived)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	open(0)
	first := testwait.Receive(t, "the first send's answer", firstAnswered)
	open(1)
	second := testwait.Receive(t, "the second send's answer", secondAnswered)
	t.Logf("the first send answered %d %s; the second %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout ||
		failure.Reason != string(sendDeliveryFailed) || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the first send, which stored the frame, answered %d %s, want 504 delivery_failed naming %q: the row withdraws nothing",
			first.Code, first.Body.String(), roles.ErrForwardStoredTooLate)
	}
	frame := firstFrameOf(t, rig, a, message)
	answer := requireAnswered(t, "the second send, which met the withdrawn frame as a duplicate", second, b)
	if answer.EventID != frame.item.EventID {
		t.Fatalf("the second send's 200 names event %s, want the frame's, %s", answer.EventID, frame.item.EventID)
	}
	heardOnce(t, toB, b, message, frame.item.EventID)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want the first send's one alone", marks)
	}
}

// A late forward past another role's withdrawn frame is judged on that frame's role. A sender
// reuses the first role's key for a second role, which A holds, and its publish meets the first
// role's withdrawn frame on A's subject and forwards it past the mark; that forward waits past its
// fence while C takes the second role, and A holds the first role again. Stored late, the forward
// would be withdrawn only if the claim of the role its frame names had moved: the first role's
// claim names A, so no mark is stored on either lane, the publish is answered 200 for the frame,
// naming no holder, and A, which holds the first role, receives the message once.
func TestALateForwardPastAFrameOfAnotherRoleIsJudgedOnThatRole(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, c = "ses_lateretry_otherrole_a", "ses_lateretry_otherrole_b", "ses_lateretry_otherrole_c"
	const role, other = "lateretry-otherrole", "lateretry-otherrole-second"
	const message = "a forward past another role's withdrawn frame, stored late"
	toB := rig.relayed(b, answerDone)
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)
	rig.claim(rig.mux, a, other)
	rig.gone(c)
	var fields map[string]any
	if err := json.Unmarshal([]byte(withdrawn.body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + other
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	// The publish's own forward meets the withdrawn frame; the forward past it, which carries the
	// frame's event id, waits.
	held, release := rig.holdForwardOf(func(item contracts.Envelope) bool { return item.EventID == withdrawn.eventID })
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)) }()
	testwait.Receive(t, "the forward past the first role's withdrawn frame waiting", held)
	rig.claim(rig.away, c, other)
	rig.idle(rig.cfg(), other)
	rig.clock.advance(56 * time.Minute)
	release()

	answer := requireAnswered(t, "the publish to the second role, whose forward past the frame was stored late",
		testwait.Receive(t, "the publish's answer once its forward was released", answered), "")
	if answer.EventID != withdrawn.eventID || answer.HolderState != "" {
		t.Fatalf("the publish names event %s and holder state %q, want the first role's frame's event, %s, and no holder", answer.EventID, answer.HolderState, withdrawn.eventID)
	}
	if marks := withdrawalMarks(t, rig, role, ""); marks != 1 {
		t.Fatalf("the first role's kept lane holds %d withdrawal marks, want the first frame's one alone", marks)
	}
	if marks := withdrawalMarks(t, rig, other, ""); marks != 0 {
		t.Fatalf("the second role's kept lane holds %d withdrawal marks, want none: the forward was withdrawn on a role its frame does not name", marks)
	}
	heardOnce(t, back, a, message, withdrawn.eventID)
	if got := framesOf(crashDrain(toB, time.Second), message); len(got) != 0 {
		t.Fatalf("%s, which no longer holds the first role, received the message %d times", b, len(got))
	}
}

// A frame the kept lane's drain forwarded is never late, whatever its issued_at says
// (frameStoredLate): a copy kept 55 minutes is forwarded to A when A takes the role, and the
// stream stores that forward while its acknowledgement is lost, so the walk leaves the copy to the
// next one. The sweep's walk forwards the copy again, the stream answers it a duplicate of the
// drain's own frame, and the walk confirms the copy with nothing more: no takeover copy is stored
// on the kept lane, and A receives the message once. Judged by its issued_at, the frame would be
// late, its takeover copy would stand on the lane, and A would be handed the message again.
func TestADrainDuplicateOfItsOwnForwardOfALongKeptCopyStoresNothingMore(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, role = "ses_lateretry_drained_a", "lateretry-drained"
	const message = "a copy kept 55 minutes whose forward's acknowledgement is lost"
	kept := rig.publish(role, message)
	if kept.status != http.StatusAccepted || !kept.Kept {
		t.Fatalf("the publish to a role nobody holds answered %d %s, want 202 kept", kept.status, kept.raw)
	}
	rig.clock.advance(55 * time.Minute)
	var lost atomic.Bool
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.EventID == kept.EventID && item.KeptAt != nil && !ack.Duplicate && lost.CompareAndSwap(false, true) {
			return bus.StoredAck{}, fmt.Errorf("%w: the row lost the acknowledgement of a forward the stream stored", bus.ErrUnacknowledged)
		}
		return ack, nil
	})
	toA := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	rig.idle(rig.cfg(), role)
	if !lost.Load() {
		t.Fatal("the drain never forwarded the kept copy: the row loses no acknowledgement")
	}
	rig.sweep(rig.cfg(), role)
	heardOnce(t, toA, a, message, kept.EventID)
	if events := rig.kept(role); len(events) != 1 {
		t.Fatalf("role %s's kept lane holds %v after the drain met its own forward as a duplicate, want the one kept copy", role, events)
	}
}

// A forward the stream stored in time is not withdrawn when its acknowledgement reaches the
// listener late: the publish's forward to A is stored, its acknowledgement is held while B takes
// the role (with no handover of its own) and the listener's clock moves 56 minutes, and released,
// it is late by the listener's clock alone. Read back, the frame is in time by the stream's own
// clock, so the publish is answered 200 naming A, no mark is stored, and the sweep's takeover pass
// copies the frame to B, which receives the message once. Withdrawn, the mark would land before
// any copy and B would never receive the message.
func TestAForwardTheStreamStoredInTimeAndAcknowledgedLateIsNotWithdrawn(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_lateack_a", "ses_lateretry_lateack_b", "lateretry-lateack"
	const message = "a forward stored in time whose acknowledgement comes late"
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	rig.claim(rig.away, a, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	stored, gate := make(chan struct{}), make(chan struct{})
	var heldOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.PayloadSummary == message {
			heldOnce.Do(func() { close(stored) })
			<-gate
		}
		return ack, nil
	})
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" stored and its acknowledgement held", stored)
	rig.claim(rig.mux, b, role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := requireAnswered(t, "the publish whose forward the stream stored in time",
		testwait.Receive(t, "the publish's answer once its acknowledgement was released", answered), a)
	if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want none: the frame was stored in time", marks)
	}
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	rig.sweep(rig.cfg(), role)
	heardOnce(t, toB, b, message, first.EventID)
}

// An edge listener stores nothing on a kept lane, so it cannot ask the stream whether a late frame
// it meets as a duplicate was withdrawn: the frame of a withdrawn late forward, met by an edge
// listener's send, is answered 503 with code maybe_stored and Retry-After 1 under
// lateFrameUnsettledPrefix, recorded forward_unsettled, and the kept lane holds nothing more.
func TestAnEdgeListenerMeetingALateFrameAnswersItUnsettled(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_lateretry_edge_a", "ses_lateretry_edge_b", "lateretry-edge"
	const message = "a late frame an edge listener meets"
	rig.relayed(b, answerDone)
	withdrawLateForwardTo(t, rig, a, b, role, message)
	frame := firstFrameOf(t, rig, a, message)
	before := rig.kept(role)

	edge := rig.cfg()
	edge.edge = &edgeGrant{}
	deps := &listenerDeps{client: rig.deps.client, registry: rig.deps.registry, sessions: rig.deps.sessions,
		consumers: rig.deps.consumers, delivery: &edge, confirmed: newConfirmedRecord(t)}
	item := frame.item
	item.DedupeKey = strings.TrimPrefix(item.DedupeKey, roleForwardDedupePrefix)
	recorder := httptest.NewRecorder()
	send := &roleSend{w: recorder, record: &requestRecord{logger: edge.logger, line: "listener publish", laneKey: "topic", item: &item},
		d: deps, ctx: t.Context(), item: item, role: role, arrived: time.Now()}
	send.hold(roles.Resolution{State: roles.Live, Holder: a})
	if _, _, answered := send.standing(t.Context(), frame.seq); !answered {
		t.Fatalf("the edge listener's send settled the late frame %d itself and answered nothing, want the 503 of a frame it cannot settle", frame.seq)
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusServiceUnavailable ||
		refusal.Code != listenerwire.CodeMaybeStored || recorder.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(refusal.Error, lateFrameUnsettledPrefix+": ") {
		t.Fatalf("the edge listener answered %d %s (Retry-After %q), want 503 code %s under %q with Retry-After 1",
			recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After"), listenerwire.CodeMaybeStored, lateFrameUnsettledPrefix)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"outcome": string(outcomeLateFrameUnsettled)}); len(lines) != 1 {
		t.Fatalf("the listener wrote %d request lines recorded %s, want 1", len(lines), outcomeLateFrameUnsettled)
	}
	if after := rig.kept(role); len(after) != len(before) {
		t.Fatalf("role %s's kept lane holds %v after the edge listener's send, %v before it: the edge stored on the lane", role, after, before)
	}
}

// A copy that a session received stands for good, whatever its age: nothing on the kept lane tells
// a copy the walk handed to a holder from one whose hour ended with no holder, so a frame whose
// copy reached another session is never handed out again. H holds the role, and the publish's
// frame F is stored for H, in time or late, and stands, since H still holds the role. X takes the
// role before H reads F: the claim's takeover pass copies F to the kept lane, and the drain hands
// the copy to X, which receives the message once. H comes back, its relay meets F while X holds the
// role and copies it again, which the stream answers a duplicate of that copy, and H takes the role
// back. More than an hour after the copy was stored, the sender's retry resolves H and meets F as a
// duplicate: it is answered 200 for F, nothing is forwarded past F, H receives nothing, and X
// receives nothing more.
func TestARetryAfterTheHourLeavesACopyAnotherSessionReceivedStanding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// late stores F past its fence, while H still holds the role.
		late bool
	}{
		{name: "a frame stored in time"},
		{name: "a frame stored late", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, _ := newLateForwardRig(t)
			const h, x, role = "ses_lateretry_delivered_h", "ses_lateretry_delivered_x", "lateretry-delivered"
			const message = "a frame whose copy another session received"
			toX := rig.relayed(x, answerDone)
			rig.gone(h)
			rig.claim(rig.away, h, role)
			body := keyedRoleMessage(t, role, crashSender, message)
			var first listenerwire.PublishResponse
			if row.late {
				held, release := rig.holdForward(message)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
				testwait.Receive(t, "the publish's forward to "+h+" passing its fence and waiting", held)
				rig.clock.advance(56 * time.Minute)
				release()
				first = requireAnswered(t, "the publish whose late forward's holder still holds the role",
					testwait.Receive(t, "the publish's answer once its forward was released", answered), h)
			} else {
				first = requireAnswered(t, "the publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), h)
			}
			if marks := withdrawalMarks(t, rig, role, ""); marks != 0 {
				t.Fatalf("the kept lane holds %d withdrawal marks, want none: %s held the role", marks, h)
			}
			frame := rig.awaitStored(contracts.LegacyAgentSubject(h), first.EventID, "the frame on "+h+"'s own subject")

			rig.claim(rig.mux, x, role)
			rig.idle(rig.cfg(), role)
			heardOnce(t, toX, x, message, first.EventID)
			back := comeBack(t, rig, h, role, message, frame.seq, true)
			rig.idle(rig.cfg(), role)
			rig.clock.advance(roleKeepWindow + time.Minute)

			retry := requireAnswered(t, "the retry more than an hour after the copy", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), h)
			if retry.EventID != first.EventID {
				t.Fatalf("the retry's 200 names event %s, want the frame's, %s", retry.EventID, first.EventID)
			}
			rig.idle(rig.cfg(), role)
			if got := framesOf(crashDrain(back, 3*time.Second), message); len(got) != 0 {
				t.Fatalf("%s received the message %d times after the retry, want none: %s received it from the copy", h, len(got), x)
			}
			if got := framesOf(crashDrain(toX, time.Second), message); len(got) != 0 {
				t.Fatalf("%s received the message %d more times after the retry", x, len(got))
			}
			if n := pastForwards(t, rig, contracts.LegacyAgentSubject(h)); n != 0 {
				t.Fatalf("%s's subject holds %d forwards past the frame, want none", h, n)
			}
		})
	}
}

// A dead letter names the key the sender gave the dropped message, its idempotency_key without the
// publish route's prefix, and tells the sender to send the message again as a new message with a
// new key: a retry under the same key is the same request, which Envoy answers as it answered the
// first send. A takeover's copy carries a dedupe key of its own, and its letter names the key of
// the message it copied, which the copy's message id keeps.
func TestADeadLetterNamesTheMessagesKeyAndAsksForANewOne(t *testing.T) {
	t.Parallel()
	const role, sender, idempotencyKey = "lateretry-letter", "ses_lateretry_letter_sender", "a-key-the-sender-gave"
	stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
	dropped := stored.Time.Add(time.Hour + time.Minute)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "a dropped message"},
		contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+idempotencyKey)
	const frameSeq = 3
	copied := item
	copied.DedupeKey = takenFrameDedupeKey(item.DedupeKey, frameSeq)
	for _, tc := range []struct {
		name  string
		item  contracts.Envelope
		msgID string
	}{
		{"a copy the publish route kept", item, bus.KeptMsgID(item.DedupeKey, role)},
		{"a takeover's copy of a frame the publish route forwarded", copied, takenFrameMsgID(item.DedupeKey, role, frameSeq)},
	} {
		at := stored
		at.MsgID = tc.msgID
		letter, _ := keptRoleDeadLetter(role, at, tc.item, dropped, keptRoleDrop{reason: deadLetterExpired})
		for _, want := range []string{"The key of the message is " + idempotencyKey + ".", "send it as a new message with a new key"} {
			if !strings.Contains(letter.Payload, want) {
				t.Fatalf("%s: the dead letter does not say %q:\n%s", tc.name, want, letter.Payload)
			}
		}
	}
}
