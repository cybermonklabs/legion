package main

import (
	"encoding/json"
	"errors"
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

// lateForwardHub is a server with JetStream whose one account holds three users: listener, held to
// natsgrant.Listener(machine) exactly as a hub renders its static user - its publish allow and deny
// lists and its subscribe list, queue groups included -, sessions, which may publish and subscribe
// to every subject, as a row's session stand-ins, its session's connection and its own reads do,
// and operator, which may do the same and applies the topology (testnats.Provisioned) before it
// returns: no listener's grant makes or changes the stream or a bucket's stream, so the listener
// finds each of them made, as the deployment's provisioning makes them before its first listener
// starts. Each store's byte limit is capped at provisionedMaxBytes. It returns the server's URL as
// the listener and as the sessions.
func lateForwardHub(t *testing.T, machine string) (listenerURL, sessionsURL string) {
	t.Helper()
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: listener, password: listener, permissions: %s },\n    { user: sessions, password: sessions },\n    { user: operator, password: operator }\n  ]\n}\n",
		grantPermissions(natsgrant.Listener(machine)))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	testnats.Provisioned(t, asUser(t, uri, "operator"), testnats.WithMaxBytesCap(provisionedMaxBytes), testnats.WithoutSessionConsumersBucket())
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

// depsOn is another listener of the deployment over the server url names, which the rig
// provisioned, connected as the user it carries, as machine: a connection, caches, a session
// delivery and a route record of its own, on the row's clock and with the rig's takeover seams, and
// with its session registry on the rig's session clock, so it judges each session the rig's
// registry stamped as the rig's registry does. Its takeover grant's answer is its own session
// delivery's, as main.go wires it. The rig records no store of its forwards, so the listener reads
// the stream's own time for each (crashRig.storedAt).
func (rig *crashRig) depsOn(url, machine string) *listenerDeps {
	rig.t.Helper()
	client, err := bus.Connect([]string{url}, heldClient(rig.t)...)
	if err != nil {
		rig.t.Fatalf("connect listener %s: %v", machine, err)
	}
	rig.t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessAt(rig.t, client, rig.harness.sessionClock.Now, nil)
	cfg := harness.config
	cfg.now = rig.clock.Now
	cfg.machineID = machine
	cfg.takeoverFaults = rig.harness.config.takeoverFaults
	delivery, err := connectSessionDelivery([]string{url}, 0, client, cfg.logger)
	if err != nil {
		rig.t.Fatalf("open listener %s's session delivery: %v", machine, err)
	}
	rig.t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(rig.t, delivery)
	cfg.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	cfg = wireTestRoleForwarder(rig.t, cfg)
	return holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions,
		consumers: delivery, delivery: &cfg, confirmed: newConfirmedRecord(rig.t)})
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
// sends again under the same key, the forward's event id, its stream sequence on the previous
// holder's own subject, and the stand-in of the session the role moved to (nil where it moved to
// no one), which has received the message once, past the withdrawal, as heard.
type lateWithdrawal struct {
	body    string
	eventID string
	seq     uint64
	toB     *sessionStandIn
	heard   relayedFrame
}

// withdrawLateForwardTo is each row's start. b, unless it is empty, registers through the rig's
// own listener with a stand-in that answers each frame done. a holds role through the listener
// that is gone, so no relay reads its subject. The publish of message resolves a, and its forward
// waits inside the listener (holdForward) while the role moves - to b, or, where b is empty, to no
// one, a handing it back - and the route's clock moves 56 minutes, past the fence. Released, the
// stream stores the forward on a's own subject, and the route withdraws it, since the claim no
// longer names a; the kept lane holds the forward's one withdrawal mark. The send then goes on past
// the withdrawal (answeredLateForward): it forwards the frame to b, which receives it once under
// the frame's event id, and answers 200 naming b; or, with no holder, keeps it for the role's next
// holder and answers 202. It never answers 504. A row's retry is the sender's send again after it
// lost that answer.
func withdrawLateForwardTo(t *testing.T, rig *crashRig, a, b, role, message string) lateWithdrawal {
	t.Helper()
	body, toB, first := heldLateForwardAnswer(t, rig, a, b, role, message, false)
	var eventID string
	var heard relayedFrame
	if b == "" {
		var kept listenerwire.PublishResponse
		if err := json.Unmarshal(first.Body.Bytes(), &kept); err != nil || first.Code != http.StatusAccepted || !kept.Kept {
			t.Fatalf("the held publish answered %d %s, want 202 kept: no session holds the role past the withdrawal", first.Code, first.Body.String())
		}
		eventID = kept.EventID
	} else {
		eventID = requireAnswered(t, "the held publish past its withdrawal", first, b).EventID
		heard = heardOnce(t, toB, b+", past the withdrawal", message, eventID)
	}
	forward := rig.awaitStored(contracts.LegacyAgentSubject(a), eventID, "the withdrawn forward on "+a+"'s own subject")
	if marks := withdrawalMarks(t, rig, role, eventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1: the row withdraws nothing", marks, eventID)
	}
	return lateWithdrawal{body: body, eventID: eventID, seq: forward.seq, toB: toB, heard: heard}
}

// heldLateForwardAnswer is withdrawLateForwardTo up to the held publish's answer, which it returns
// unjudged with the publish's body and b's stand-in (nil where b is empty), for a row whose answer
// past the withdrawal is its subject. With pastWindow, the forward stays held until the send's first
// window (publishDeliveryWindow, from the request's arrival) has ended in real time, as it has for
// any request whose forward the stream stored past its fence, 55 minutes after its arrival.
func heldLateForwardAnswer(t *testing.T, rig *crashRig, a, b, role, message string, pastWindow bool) (string, *sessionStandIn, *httptest.ResponseRecorder) {
	t.Helper()
	var toB *sessionStandIn
	if b != "" {
		toB = rig.relayed(b, answerDone)
	}
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	body := keyedRoleMessage(t, role, crashSender, message)
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	sent := time.Now()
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
	if pastWindow {
		ended := sent.Add(publishDeliveryWindow + time.Second)
		testwait.Until(t, "the send's first window to end", func() (string, bool) {
			return time.Now().UTC().Format(time.RFC3339Nano), time.Now().After(ended)
		})
	}
	release()
	return body, toB, testwait.Receive(t, "the held publish's answer once its forward was released", answered)
}

// withdrawalMarks is how many withdrawal marks of eventID role's kept lane holds (isWithdrawnFrame),
// of every event where eventID is empty.
func withdrawalMarks(t *testing.T, rig *crashRig, role, eventID string) int {
	t.Helper()
	return countStoredMatching(t, rig, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			return false
		}
		item := frame.envelope()
		return (eventID == "" || item.EventID == eventID) && isWithdrawnFrame(item.DedupeKey, stored.MsgID, role)
	})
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

// crashDrain reads standIn's frames until none arrives for quiet. The late-forward rows of these
// files read with it; no row of the crash rig's own files does since they read up to a marker
// (crashRig.throughHandover), so it stands here beside its callers.
func crashDrain(standIn *sessionStandIn, quiet time.Duration) []relayedFrame {
	var got []relayedFrame
	for {
		select {
		case frame := <-standIn.frames:
			got = append(got, frame)
		case <-time.After(quiet):
			return got
		}
	}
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
// t unless it received message exactly once, under eventID. It returns that frame.
func heardOnce(t *testing.T, standIn *sessionStandIn, who, message, eventID string) relayedFrame {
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
	return got[0]
}

// heardUnderItsEventID reads standIn's frames of message until quiet, after first, the frame of
// it standIn was handed already, and fails t unless every further frame of message carries
// first's event id, and there is at most one: the takeover copy a duplicate of a late frame stores,
// which stands and which the lane's handover hands the role's holder (lateFrameWithdrawn), under
// a dedupe key of its own and the message's one event id. A host's dedupe drops a frame whose
// event id it already took (createDeliveryDedupe; envoy-client's delivery-dedupe.test.ts, "a
// takeover's copy of a message the host already showed is a repeat by its event id, under its own
// key"), so the host shows the message once. A further frame under another event id would be a
// second message to the host, which this fails.
func heardUnderItsEventID(t *testing.T, standIn *sessionStandIn, who, message string, first relayedFrame) {
	t.Helper()
	extra := framesOf(crashDrain(standIn, 2*time.Second), message)
	if first.item.EventID == "" || len(extra) > 1 || (len(extra) == 1 && extra[0].item.EventID != first.item.EventID) {
		t.Fatalf("%s was handed the message under %v after %s, want at most one frame more, under %s, which its host drops",
			who, frameEvents(extra), first.item.EventID, first.item.EventID)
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

// sendCost counts what the listener asks of the stream on the wire while a row watches: its
// stored-message reads of a holder's agent subject and of a role's kept lane, and its publishes on
// that lane.
type sendCost struct {
	frameReads, laneReads, lanePublishes atomic.Int64
}

// watchSendCost starts counting, as a session's connection, the stored-message reads of holder's
// agent subject and the kept lane or kept prefix, which name the subject in their request
// (bus.Client.NextStoredMessage), and the publishes on the default kept lane, until the row ends.
func watchSendCost(t *testing.T, rig *crashRig, role, holder string) *sendCost {
	t.Helper()
	cost := &sendCost{}
	agent := strconv.Quote(contracts.LegacyAgentSubject(holder))
	lane := bus.KeptRoleSubject(role)
	quotedLane := strconv.Quote(lane)
	quotedPrefix, _ := json.Marshal(bus.KeptTopicPrefix + ">")
	reads, err := rig.lane.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		switch {
		case strings.Contains(string(msg.Data), quotedLane), strings.Contains(string(msg.Data), string(quotedPrefix)):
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

// counts waits for the watch's subscription handlers before reading their counters.
func (c *sendCost) counts(t *testing.T, rig *crashRig) (frameReads, laneReads, lanePublishes int64) {
	t.Helper()
	if err := rig.lane.Flush(); err != nil {
		t.Fatal(err)
	}
	handled := make(chan struct{})
	if err := rig.lane.Barrier(func() { close(handled) }); err != nil {
		t.Fatalf("set a barrier behind the watch's messages: %v", err)
	}
	testwait.Receive(t, "the watch's handlers to count every message the flush brought", handled)
	return c.frameReads.Load(), c.laneReads.Load(), c.lanePublishes.Load()
}

// pastForwards is how many messages the stream holds on subject under a Nats-Msg-Id past a
// withdrawn frame (withdrawnForwardMsgID).
func pastForwards(t *testing.T, rig *crashRig, subject string) int {
	t.Helper()
	return countStoredMatching(t, rig, subject, func(stored bus.StoredMessage) bool {
		return strings.Contains(stored.MsgID, withdrawnFrameMark)
	})
}

func countStoredMatching(t *testing.T, rig *crashRig, subject string, matches func(bus.StoredMessage) bool) int {
	t.Helper()
	count := 0
	for next := uint64(1); ; {
		stored, err := rig.harness.client.NextStoredMessage(testwait.Context(t), subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return count
		}
		if err != nil {
			t.Fatalf("read %s from sequence %d: %v", subject, next, err)
		}
		next = stored.Sequence + 1
		if matches(stored) {
			count++
		}
	}
}
