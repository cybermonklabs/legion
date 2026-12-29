package main

import (
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stoppedOwnerEdge   = "stopped-owner-edge"
	stoppedOwnerBeside = "stopped-owner-beside"
)

type stoppedOwnerRig struct {
	*aloneRig
	binary       string
	edge, beside *aloneListener
	broker       *ciphertokentest.StubBroker
	caller       *ciphertokentest.Caller
	forms        *formServer
}

func startStoppedOwnerRig(t *testing.T) *stoppedOwnerRig {
	t.Helper()
	rig := &stoppedOwnerRig{
		aloneRig: startAloneRig(t), binary: aloneListenerBinary(t),
		broker: ciphertokentest.NewStubBroker(t), caller: ciphertokentest.NewCaller(t),
	}
	js := rig.publisher.JS()
	captureLanes(t, js)
	rig.forms = &formServer{writers: [3]natsgo.JetStreamContext{js, js, js}}
	rig.broker.Repositories(edgeProject, formsOwner+"/"+formsRepo)
	rig.edge = &aloneListener{
		listenerProcess: startEdgeListenerProcess(t, rig.binary, rig.uri, stoppedOwnerEdge, edgeProject, rig.broker.Server.URL, edgeAccountToken,
			"ENVOY_UNPLACEABLE_RETRY_WINDOW="+aloneProcessWindow.String()),
		name:    "the edge",
		durable: bus.ListenerDurable(stoppedOwnerEdge),
	}
	rig.beside = rig.start(t, "beside Dispatch", stoppedOwnerBeside, bus.NoSessionConsumerGrantEnvVar+"=true")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the edge's output:\n%s", rig.edge.Output.String())
		}
	})
	rig.edge.waitHealthy(t)
	return rig
}

func (r *stoppedOwnerRig) start(t *testing.T, name, machineID string, env ...string) *aloneListener {
	t.Helper()
	listener := startAloneListener(t, r.binary, r.uri, name, machineID, env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of listener %s:\n%s", name, listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	return listener
}

func (r *stoppedOwnerRig) others() []*aloneListener { return append(r.listeners(), r.beside) }

func (r *stoppedOwnerRig) callEdge(t *testing.T, sessionID, method, path, body string) {
	t.Helper()
	token := "access-token-of-" + sessionID
	answer := sessionAnswer(sessionID, "outside@example.com", r.caller.JKT())
	answer.Projects = []string{edgeProject}
	r.broker.Says(token, answer)
	if status, answered := edgeProcessCall(t, r.caller, r.edge.listenerProcess, token, method, path, body); status != http.StatusOK {
		t.Fatalf("%s %s for %s through the edge: status %d %s", method, path, sessionID, status, answered)
	}
}

func (r *stoppedOwnerRig) awaitRegistered(t *testing.T, sessionID, machineID string) {
	t.Helper()
	for _, listener := range r.others() {
		listener.awaitSessionMachine(t, sessionID, machineID)
		listener.awaitInterest(t, sessionID, machineID)
	}
}

func (r *stoppedOwnerRig) registerAtEdge(t *testing.T, sessionID string) {
	t.Helper()
	r.callEdge(t, sessionID, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	r.awaitRegistered(t, sessionID, stoppedOwnerEdge)
}

func (r *stoppedOwnerRig) awaitStopped(t *testing.T, sessionID, machineID string) {
	t.Helper()
	for _, listener := range r.others() {
		listener.awaitUnlisted(t, sessionID)
		listener.awaitInterest(t, sessionID, machineID)
	}
}

func (r *stoppedOwnerRig) stopAtEdge(t *testing.T, sessionID string) {
	t.Helper()
	r.callEdge(t, sessionID, http.MethodDelete, "/v1/sessions/"+sessionID, "")
	r.awaitStopped(t, sessionID, stoppedOwnerEdge)
}

func everyCopy(t *testing.T, sessionID string) []formsCopy {
	t.Helper()
	own := contracts.LegacyAgentSubject(sessionID)
	return append(ownFormCopies(t, sessionID), newFormsCopy(t, own, byListener, newEnvelope("agent", own, "a message on the agent subject"), nil))
}

func (r *stoppedOwnerRig) requireOneWakePerCopy(t *testing.T, sessionID string, waits ...*aloneListener) {
	t.Helper()
	waits = append(r.listeners(), waits...)
	copies := everyCopy(t, sessionID)
	seqs := r.forms.storeAll(t, copies)
	firsts := make([][]ackRecord, len(copies))
	for i, stored := range copies {
		for _, listener := range waits {
			first := r.acks.answer(t, listener.durable, seqs[i], 1)
			if !first.waited(aloneProcessWindow) {
				t.Errorf("listener %s sent %s to the copy on %s, want a NAK asking the server to wait the agent wait, %s", listener.name, first, stored.subject, aloneProcessWindow)
			}
			firsts[i] = append(firsts[i], first)
		}
		r.requireAcknowledged(t, r.beside, seqs[i], 1)
	}
	if t.Failed() {
		t.FailNow()
	}
	requireWakes(t, r.storedWakes(t, sessionID), 0)
	for i, stored := range copies {
		r.requireEachDecided(t, seqs[i], firsts[i], waits...)
		if wakes := r.storedWakes(t, sessionID); len(wakes) != i+1 {
			t.Fatalf("the stream holds %d wake reports for the session once %d of its copies are decided, the last on %s, want one for each", len(wakes), i+1, stored.subject)
		}
	}
	r.awaitOutput(t)
	r.beside.awaitOutput(t)
	for _, stored := range copies {
		for _, listener := range r.listeners() {
			if got := aloneLines(listener.listenerProcess, "listener agent wake reported", sessionID, stored.eventID); got != 1 {
				t.Errorf("listener %s logged %d wakes for the copy on %s, want one", listener.name, got, stored.subject)
			}
		}
	}
	if got := aloneLines(r.beside.listenerProcess, "listener agent wake reported", sessionID, ""); got != 0 {
		t.Errorf("the listener beside Dispatch logged %d wakes of %s, want none: it cannot tell a copy that the session took before it stopped", got, sessionID)
	}
}

func TestAStoppedSessionWakesOnceWhicheverListenerItsRowNames(t *testing.T) {
	t.Parallel()
	rig := startStoppedOwnerRig(t)

	t.Run("its row names an edge listener, which reports no wake", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_owner_edge_" + id.New()
		rig.registerAtEdge(t, sessionID)
		rig.stopAtEdge(t, sessionID)
		rig.requireOneWakePerCopy(t, sessionID, rig.edge)
	})

	t.Run("its row names a listener that is down", func(t *testing.T) {
		t.Parallel()
		const machineID = "stopped-owner-down"
		sessionID := "ses_owner_down_" + id.New()
		owner := rig.start(t, "down", machineID)
		postListener(t, owner.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
		rig.awaitRegistered(t, sessionID, machineID)
		rig.stopCleanly(t, owner, sessionID)
		rig.awaitStopped(t, sessionID, machineID)
		owner.Terminate(t)
		owner.WaitExit(t, "SIGTERM")
		rig.requireOneWakePerCopy(t, sessionID)
	})

	t.Run("a live session behind the edge gets each copy once and no wake", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_owner_live_" + id.New()
		standIn := startSessionStandIn(t, rig.uri, sessionID, answerDone)
		rig.registerAtEdge(t, sessionID)
		copies := everyCopy(t, sessionID)
		seqs := rig.forms.storeAll(t, copies)
		for _, seq := range seqs {
			for _, listener := range append(rig.others(), rig.edge) {
				rig.requireAcknowledged(t, listener, seq, 1)
			}
		}
		requireOwnCopies(t, standIn, sessionID, copies, seqs)
		rig.noneThroughMarkerOnceAcked(t, standIn, sessionID, slices.Max(seqs), "a marker after the copies")
		requireWakes(t, rig.storedWakes(t, sessionID), 0)
	})

	t.Run("a send to a session that stopped behind the edge wakes it from the route alone", func(t *testing.T) {
		t.Parallel()
		sessionID := "ses_owner_sent_" + id.New()
		rig.registerAtEdge(t, sessionID)
		rig.stopAtEdge(t, sessionID)
		rig.requireRouteWakeAlone(t, sessionID)
	})

	t.Run("a copy that the session took before it stopped wakes it from no listener", func(t *testing.T) {
		t.Parallel()
		const name, machineID = "late", "stopped-owner-late"
		sessionID := "ses_owner_took_" + id.New()
		late := rig.start(t, name, machineID)
		standIn := startSessionStandIn(t, rig.uri, sessionID, answerDone)
		rig.registerAtEdge(t, sessionID)
		late.Terminate(t)
		late.WaitExit(t, "SIGTERM")
		stored := dispatchFormCopy(t, formsProject, sessionID)
		seq := rig.forms.store(t, stored)
		requireOwnCopies(t, standIn, sessionID, []formsCopy{stored}, []uint64{seq})
		awaitAcked(t, rig.consumers, sessionID, seq)
		rig.stopAtEdge(t, sessionID)

		late = rig.start(t, name, machineID)
		firsts := rig.requireEachWaited(t, seq, late)
		rig.requireEachDecided(t, seq, firsts, late)
		requireWakes(t, rig.storedWakes(t, sessionID), 0)
	})
}

func TestACopyJudgedWhileItsSessionWasLiveElsewhereStillWakesItOnceItStops(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	wakes := agentWakeProbe(t, harness)
	sessionID := "ses_owner_attempt_" + id.New()
	own := contracts.LegacyAgentSubject(sessionID)
	if _, err := harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "other-machine"}, []string{own}); err != nil {
		t.Fatalf("register %s through another listener: %v", sessionID, err)
	}
	if err := harness.sessions.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Delivery: session.DeliveryConsumer, Epoch: "e"}); err != nil {
		t.Fatalf("store the record of %s: %v", sessionID, err)
	}
	copied := marshalListenerEnvelope(t, listenerTestEnvelope(own, "attempt-"+sessionID))
	harness.coreHandler(&natsgo.Msg{Data: copied})
	if reports := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(reports) != 0 {
		t.Fatalf("the live session's copy was reported as %+v, want no wake", reports)
	}

	if err := harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("stop %s: %v", sessionID, err)
	}
	harness.coreHandler(&natsgo.Msg{Data: copied})
	if got := counterValue(t, metricsBody(t, harness), deliveredSeries("wake_reported")); got != 1 {
		t.Fatalf("%s = %d after the second copy of the event, want 1", deliveredSeries("wake_reported"), got)
	}
	awaitWake(t, wakes, wakeKindAgent, sessionID)
}
