package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
)

const lateForwardMachine = "test-machine"

const lateForwardProcess = "process-of-the-previous-holder"

func lateForwardHub(t *testing.T, machine string) (listenerURL, sessionsURL string) {
	t.Helper()
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: listener, password: listener, permissions: %s },\n    { user: sessions, password: sessions }\n  ]\n}\n",
		grantPermissions(natsgrant.Listener(machine, storeWords)))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return asUser(t, uri, "listener"), asUser(t, uri, "sessions")
}

func newLateForwardRig(t *testing.T) (*crashRig, string) {
	t.Helper()
	listenerURL, sessionsURL := lateForwardHub(t, lateForwardMachine)
	rig := newCrashRigAs(t, listenerURL, sessionsURL)
	if machine := rig.cfg().machineID; machine != lateForwardMachine {
		t.Fatalf("the rig's listener runs as machine %q, and its grant is rendered for %q", machine, lateForwardMachine)
	}
	return rig, listenerURL
}

func (rig *crashRig) depsOn(url, machine string) *listenerDeps {
	rig.t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(rig.t, bus.WithReplicas(1))...)
	if err != nil {
		rig.t.Fatalf("connect listener %s: %v", machine, err)
	}
	rig.t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessAt(rig.t, client, rig.harness.sessionClock.Now, nil)
	cfg := harness.config
	cfg.now = rig.clock.Now
	cfg.machineID = machine
	cfg.takeoverFaults = rig.harness.config.takeoverFaults
	delivery, err := connectSessionDelivery([]string{url}, 0, client, cfg.logger, heldClient(rig.t)...)
	if err != nil {
		rig.t.Fatalf("open listener %s's session delivery: %v", machine, err)
	}
	rig.t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(rig.t, delivery)
	cfg.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	holdDeliveryBounds(&cfg)
	cfg = wireTestRoleForwarder(rig.t, cfg)
	return holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions,
		consumers: delivery, delivery: &cfg, confirmed: newConfirmedRecord(rig.t)})
}

func (rig *crashRig) routesOf(listenerURL, machine string) *http.ServeMux {
	rig.t.Helper()
	_, routes := rig.listenerOn(listenerURL, machine)
	return routes
}

func (rig *crashRig) listenerOn(listenerURL, machine string) (*listenerDeps, *http.ServeMux) {
	rig.t.Helper()
	deps := rig.depsOn(listenerURL, machine)
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, machine, deps.delivery.logger)
	return deps, routes
}

func (rig *crashRig) handOvers(deps *listenerDeps, _ *http.ServeMux) *http.ServeMux {
	useDispatchPrincipal(deps, rigDispatchPrincipal)
	pass := newRolePass(deps, &atomic.Bool{}, newListenerRequests(metrics.New()), deps.delivery.logger)
	routes := http.NewServeMux()
	routes.HandleFunc("POST "+publishRoute, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			rig.t.Errorf("read the hand-over: %v", err)
		}
		answer := &passedAnswer{header: w.Header()}
		pass.publish(answer, body, rig.clock.Now())
		w.WriteHeader(answer.status)
		_, _ = w.Write(answer.body.Bytes())
	})
	return routes
}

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

type lateWithdrawal struct {
	body    string
	eventID string
	seq     uint64
	toB     *sessionStandIn
	heard   relayedFrame
}

func withdrawLateForwardTo(t *testing.T, rig *crashRig, a, b, role, message string) lateWithdrawal {
	t.Helper()
	return withdrawLateForwardOf(t, rig, rig.mux, keyedRoleMessage(t, role, crashSender, message), a, b, role, message)
}

func withdrawLateForwardOf(t *testing.T, rig *crashRig, routes *http.ServeMux, body, a, b, role, message string) lateWithdrawal {
	t.Helper()
	toB, first := heldLateForwardAnswer(t, rig, routes, body, a, b, role, message, false)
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

func heldLateForwardAnswer(t *testing.T, rig *crashRig, routes *http.ServeMux, body, a, b, role, message string, pastWindow bool) (*sessionStandIn, *httptest.ResponseRecorder) {
	t.Helper()
	var toB *sessionStandIn
	if b != "" {
		toB = rig.relayed(b, answerDone)
	}
	rig.gone(a)
	if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
	}
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	sent := time.Now()
	go func() { answered <- rig.serve(routes, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+a+" passing its fence and waiting", held)
	if b == "" {
		releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	} else {
		rig.claim(rig.mux, b, role)
	}
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	if pastWindow {
		ended := sent.Add(publishDeliveryWindow + time.Second)
		testwait.Until(t, "the send's first window to end", func() (string, bool) {
			return time.Now().UTC().Format(time.RFC3339Nano), time.Now().After(ended)
		})
	}
	release()
	return toB, testwait.Receive(t, "the held publish's answer once its forward was released", answered)
}

func withdrawalMarks(t *testing.T, rig *crashRig, role, eventID string) int {
	t.Helper()
	return countStoredMatching(t, rig, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
		frame, err := roleframe.Read(stored.Data)
		if err != nil {
			return false
		}
		item := frame.Envelope()
		return (eventID == "" || item.EventID == eventID) && isWithdrawnFrame(item, stored, role)
	})
}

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

func framesOf(got []relayedFrame, message string) []relayedFrame {
	var of []relayedFrame
	for _, frame := range got {
		if frame.item.PayloadSummary == message {
			of = append(of, frame)
		}
	}
	return of
}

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

func heardNothingMore(t *testing.T, standIn *sessionStandIn, who, message string) {
	t.Helper()
	if extra := framesOf(crashDrain(standIn, 2*time.Second), message); len(extra) != 0 {
		t.Fatalf("%s was handed the message again under %v, want no frame more", who, frameEvents(extra))
	}
}

func requireAnswered(t *testing.T, what string, recorder *httptest.ResponseRecorder, holder string) listenerwire.PublishResponse {
	t.Helper()
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || answer.Holder != holder {
		t.Fatalf("%s answered %d %s, want 200 naming the holder %s", what, recorder.Code, recorder.Body.String(), holder)
	}
	return answer
}

type sendCost struct {
	frameReads, laneReads, lanePublishes atomic.Int64

	reads *natsgo.Subscription
	mu    sync.Mutex
	at    []uint64
}

func watchSendCost(t *testing.T, rig *crashRig, role string) *sendCost {
	t.Helper()
	cost := &sendCost{}
	lane := bus.KeptRoleSubject(role)
	quotedLane := strconv.Quote(lane)
	quotedPrefix, _ := json.Marshal(bus.KeptTopicPrefix + ">")
	reads, err := rig.lane.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		seq, exact := readsOneSequence(msg.Data)
		switch {
		case strings.Contains(string(msg.Data), quotedLane), strings.Contains(string(msg.Data), string(quotedPrefix)):
			cost.laneReads.Add(1)
		case exact:
			cost.mu.Lock()
			cost.at = append(cost.at, seq)
			cost.mu.Unlock()
		}
	})
	if err != nil {
		t.Fatalf("watch the stored-message reads: %v", err)
	}
	cost.reads = reads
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

func readsOneSequence(request []byte) (seq uint64, exact bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(request, &fields) != nil || len(fields) != 1 {
		return 0, false
	}
	err := json.Unmarshal(fields["seq"], &seq)
	return seq, err == nil
}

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
	if err := c.reads.Unsubscribe(); err != nil {
		t.Fatalf("end the watch of the stored-message reads: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, seq := range c.at {
		stored, err := rig.harness.client.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read which subject holds sequence %d: %v", seq, err)
		}
		switch {
		case strings.HasPrefix(stored.Subject, contracts.AgentTopicPrefix):
			c.frameReads.Add(1)
		case strings.HasPrefix(stored.Subject, bus.KeptTopicPrefix):
			c.laneReads.Add(1)
		}
	}
	return c.frameReads.Load(), c.laneReads.Load(), c.lanePublishes.Load()
}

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
