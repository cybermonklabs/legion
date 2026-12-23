package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// A Legion agent of PRIV whose session has no entry, whose known-session record names INFRA, and
// whose plugin still answers the probe of its relay subject. While PRIV is private, a token naming
// only INFRA that sends to it is answered as a session no listener has heard of, with nothing
// stored, nothing handed off and no wake reported, as it is while the plugin does not answer: the
// private rule's word on the agent's project is read whether or not the message may be handed
// off, and a running session's never may. The controls store the message for the running
// session: PRIV public, and a token naming PRIV.
func TestARunningLegionAgentOfAPrivateProjectIsRefusedToATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const agent = "ses_priv_running_agent"
	send := `{"target_session":"` + agent + `","source_session":"` + privIntruder + `","message":"for PRIV's running architect"}`
	setUp := func(t *testing.T, private bool) *privateRig {
		t.Helper()
		rig := newPrivateRig(t)
		withLegionAgent(t, rig.deps, legionAgentEntry(agent, "PRIV-7", "architect"))
		requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the INFRA session's registration")
		registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, agent)
		startSessionStandIn(t, rig.url, agent, answerDone)
		if private {
			rig.makePrivate(t, "PRIV")
		}
		return rig
	}
	t.Run("private", func(t *testing.T) {
		t.Parallel()
		rig := setUp(t, true)
		answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), sendRoute, send)
		requireStatus(t, answer, http.StatusNotFound, "the INFRA token's send to PRIV's running agent")
		if want := unknownSession(agent); !strings.Contains(answer.Body.String(), want.Error) {
			t.Errorf("the refused send answers %s, want the answer of a session no listener has heard of", answer.Body.String())
		}
		if storedOn(t, rig, agent) {
			t.Errorf("the refused send stored a message on %s", contracts.LegacyAgentSubject(agent))
		}
		if count, data := handoffs(t, rig.harness.client, agent); count != 0 {
			t.Errorf("the stream holds %d hand-offs for %s, want none; the last: %s", count, agent, data)
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
	})
	for _, control := range []struct {
		name    string
		private bool
		token   func(rig *privateRig) string
	}{
		{"public (control)", false, func(rig *privateRig) string { return rig.namedToken(privIntruder, "INFRA") }},
		{"a token naming the project (control)", true, func(rig *privateRig) string { return rig.personToken(privIntruder, "INFRA", "PRIV") }},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			rig := setUp(t, control.private)
			answer := readSendAnswer(t, rig.call(t, http.MethodPost, control.token(rig), sendRoute, send))
			answer.requireAnswer(t, "the send to the running agent", sessionStateConnected, session.Unresponsive)
			if !storedOn(t, rig, agent) {
				t.Errorf("the send stored nothing on %s", contracts.LegacyAgentSubject(agent))
			}
			if count, data := handoffs(t, rig.harness.client, agent); count != 0 {
				t.Errorf("the stream holds %d hand-offs for %s, whose plugin answers, want none; the last: %s", count, agent, data)
			}
		})
	}
}

// A listener whose NATS user may not publish the probe cannot tell whether a session with no entry
// within the gone horizon runs, so no route that probes reads it stopped, or absent: the send is
// the retryable 503 with Retry-After: 1, with nothing stored, handed off or woken, and so are GET
// /v1/registry/<id> asked with include=unresponsive or include=stopped and GET
// /v1/sessions?include=unresponsive, as a store read that did not answer is. The denial is the
// server's own, as in TestASendAnswersConnectedWhenTheListenerMayNotProbe, and the plugin, which
// would answer, is never asked. The control is the registry read asked with neither, which probes
// nothing and answers the 404 it always did.
func TestASessionWithNoEntryWhoseProbeIsDeniedIsAskedAgainInEveryRoute(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, listenerGrant(bus.DeliverSubjectPrefix+">"), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, uri)
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	conn := testnats.Connect(t, uri)
	wakes, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake subscription: %v", err)
	}

	const denied = "ses_denied_probe_no_entry"
	rig.register(t, denied, deliveryModes(nil))
	rig.stop(t, denied)
	plugin := startSessionStandIn(t, uri, denied, answerDone)

	retried := func(t *testing.T, what string, recorder *httptest.ResponseRecorder) {
		t.Helper()
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
			!strings.HasPrefix(recorder.Body.String(), `{"error":"`+busUnansweredPrefix+`: `) {
			t.Errorf("%s: status %d, Retry-After %q, body %s; want the retryable 503 of a bus that did not answer",
				what, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
	}
	sent := httptest.NewRecorder()
	rig.mux.ServeHTTP(sent, sendRequest(t, denied, nil))
	retried(t, "a send to a session with no entry whose probe the server denies", sent)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(denied)); held != 0 {
		t.Errorf("the send whose probe was denied stored %d messages for %s, want none", held, denied)
	}
	for _, query := range []string{"?include=unresponsive", "?include=stopped", "?include=unresponsive,stopped"} {
		retried(t, "GET /v1/registry/"+denied+query, rig.registryRoute(t, denied, query))
	}
	listed := httptest.NewRecorder()
	rig.mux.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
	retried(t, "GET /v1/sessions?include=unresponsive", listed)
	if plain := rig.registryRoute(t, denied, ""); plain.Code != http.StatusNotFound {
		t.Errorf("GET /v1/registry/%s, which probes nothing: status %d, body %s; want 404", denied, plain.Code, plain.Body.String())
	}
	if probed := plugin.probed.Load(); probed != 0 {
		t.Errorf("the plugin was probed %d times, so the publish was not denied", probed)
	}
	requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, denied)
}

// A copy on the agent subject of a session with no entry, whose plugin answers the probe of its
// relay subject, is the session's own consumer's, as the send route stored it: the durable's
// redelivery after the agent wait probes the session and, while its plugin answers, sends the copy
// back for another wait with no hand-off and no wake. Once nothing answers, the next redelivery
// reports the session's wake, as it does for every session with no entry that does not run.
func TestTheDurableLeavesACopyToASessionWithNoEntryWhilePluginAnswersAndWakesItOnceNothingDoes(t *testing.T) {
	t.Parallel()
	const target = "ses_durable_no_entry_running"
	harness := unplaceableHarness(t)
	plugin := startSessionStandIn(t, testnats.URL(t), target, answerDone)
	wakes := agentWakeProbe(t, harness)
	acks := watchHarnessAcks(t)
	cfg := harness.config
	cfg.unplaceableRetryWindow = capWait
	cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
	run := startUnplaceableDelivery(t, harness, cfg, target)

	first := acks.answer(t, run.consumer, run.seq, 1)
	if !first.waited(capWait) {
		t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
	}
	acks.redeliverNow(t, first)
	second := acks.answer(t, run.consumer, run.seq, 2)
	if !second.waited(capWait) {
		t.Fatalf("the handler sent %s to the redelivery of a copy whose session's plugin answers, want another wait of %s", second, capWait)
	}
	if probed := plugin.probed.Load(); probed != 1 {
		t.Fatalf("the plugin was probed %d times by the redelivery, want once", probed)
	}
	if lines := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(lines) != 0 {
		t.Fatalf("%d wake lines while the session's plugin answers, want none:\n%s", len(lines), harness.logs.String())
	}
	if count, data := handoffs(t, harness.client, target); count != 0 {
		t.Fatalf("the stream holds %d hand-offs for %s, whose plugin answers, want none; the last: %s", count, target, data)
	}

	plugin.close()
	awaitNoRelaySubscriber(t, testnats.URL(t), target)
	acks.redeliverNow(t, second)
	if third := acks.answer(t, run.consumer, run.seq, 3); !third.acknowledged() {
		t.Fatalf("the handler sent %s to the redelivery once nothing answers the probe, want the acknowledgement of a reported wake", third)
	}
	awaitWake(t, wakes, wakeKindAgent, target)
}

// One message under one idempotency key takes one destination: a retry keeps the one its first
// accepted send took, whatever the retry's probe of the session meets, so the stream never holds
// both the copy stored for the session (under the send's message id on its agent subject) and a
// hand-off to its Legion daemon. A first send to a Legion agent with no entry whose plugin
// answers is stored for the session, and its retry once the plugin's subscriber is silent hands
// nothing off: it is answered the stored copy as a duplicate, stopped. A first send whose probe
// meets silence is handed to the daemon, and its retry once the plugin answers stores nothing: it
// is answered the hand-off as a duplicate.
//
//nolint:paralleltest // silence is read only once the probe's one second (connectionProbeTimeout) has passed on the real clock, which the routes run on here.
func TestARetryUnderOneIdempotencyKeyKeepsTheDestinationItsFirstSendTook(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	const storedFirst, handedFirst = "ses_one_key_stored_first", "ses_one_key_handed_first"
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(storedFirst, "INFRA-301", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(handedFirst, "INFRA-302", "implementer"))
	plugins := map[string]*sessionStandIn{}
	for _, sessionID := range []string{storedFirst, handedFirst} {
		rig.register(t, sessionID, deliveryModes(nil))
		rig.stop(t, sessionID)
		plugins[sessionID] = startSessionStandIn(t, rig.url, sessionID, answerDone)
	}
	copies := func(t *testing.T, sessionID string) (stored, handed uint64) {
		t.Helper()
		handed, _ = handoffs(t, rig.harness.client, sessionID)
		return rig.storedOn(t, contracts.LegacyAgentSubject(sessionID)), handed
	}

	t.Run("answered, then silent", func(t *testing.T) {
		key := map[string]any{"idempotency_key": "one-key-stored-first"}
		first := rig.send(t, storedFirst, key)
		first.requireAnswer(t, "the first send, whose probe the plugin answers", sessionStateConnected, session.Unresponsive)
		if stored, handed := copies(t, storedFirst); stored != 1 || handed != 0 {
			t.Fatalf("the first send left %d stored copies and %d hand-offs, want the one stored copy", stored, handed)
		}
		plugins[storedFirst].silent.Store(true)
		retry := rig.send(t, storedFirst, key)
		retry.requireAnswer(t, "the retry, whose probe meets silence", sessionStateStopped, session.Gone)
		if !strings.Contains(retry.raw, `"duplicate":true`) {
			t.Errorf("the retry answers %s, want the stored copy as a duplicate", retry.raw)
		}
		if stored, handed := copies(t, storedFirst); stored != 1 || handed != 0 {
			t.Errorf("one key left %d stored copies and %d hand-offs, want the first send's stored copy alone", stored, handed)
		}
	})

	t.Run("silent, then answered", func(t *testing.T) {
		key := map[string]any{"idempotency_key": "one-key-handed-first"}
		plugins[handedFirst].silent.Store(true)
		first := rig.send(t, handedFirst, key)
		if first.status != http.StatusOK || first.Recipient != handedFirst || first.State != "" || first.RecipientState != string(session.Gone) {
			t.Fatalf("the first send, whose probe meets silence: status %d, body %s; want 200 handed off to the agent's daemon", first.status, first.raw)
		}
		if stored, handed := copies(t, handedFirst); stored != 0 || handed != 1 {
			t.Fatalf("the first send left %d stored copies and %d hand-offs, want the one hand-off", stored, handed)
		}
		plugins[handedFirst].silent.Store(false)
		retry := rig.send(t, handedFirst, key)
		if retry.status != http.StatusOK || retry.Recipient != handedFirst || retry.State != "" || retry.RecipientState != string(session.Gone) ||
			!strings.Contains(retry.raw, `"duplicate":true`) {
			t.Errorf("the retry, whose probe the plugin answers: status %d, body %s; want 200, the hand-off as a duplicate", retry.status, retry.raw)
		}
		if stored, handed := copies(t, handedFirst); stored != 0 || handed != 1 {
			t.Errorf("one key left %d stored copies and %d hand-offs, want the first send's hand-off alone", stored, handed)
		}
	})
}

// An entry the session copy still holds past the gone horizon, before the bucket's age removes it,
// is gone to the send route and the registry read, which answer a session with no entry from its
// known-session record and the probe of its relay subject: one whose plugin answers is
// unresponsive in both, and GET /v1/sessions?include=unresponsive lists it so too, though no
// heartbeat of it has left the copy. The control is the list asked without include, which lists
// no such session.
func TestTheListListsASessionWhoseEntryIsPastTheGoneHorizonWhilePluginAnswers(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	const lingering = "ses_list_past_the_horizon"
	startSessionStandIn(t, rig.url, lingering, answerDone)
	rig.register(t, lingering, deliveryModes(nil))
	rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
	entry, state := rig.deps.sessions.Lookup(lingering)
	if state != session.Gone || entry.UpdatedAt == 0 {
		t.Fatalf("the session copy answers %s for %s with entry %+v, want the gone entry it still holds", state, lingering, entry)
	}

	sent := rig.send(t, lingering, nil)
	sent.requireAnswer(t, "a send to a session whose entry is past the gone horizon and whose plugin answers", sessionStateConnected, session.Unresponsive)
	read := rig.registryRoute(t, lingering, "?include=unresponsive")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"state":"unresponsive"`) {
		t.Errorf("GET /v1/registry/%s?include=unresponsive: status %d, body %s; want 200 unresponsive", lingering, read.Code, read.Body.String())
	}
	rows := func(query string) map[string]listenerwire.SessionInfo {
		t.Helper()
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions"+query, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /v1/sessions%s: status %d, body %s; want 200", query, recorder.Code, recorder.Body.String())
		}
		var listed []listenerwire.SessionInfo
		if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil {
			t.Fatalf("decode GET /v1/sessions%s: %s: %v", query, recorder.Body.String(), err)
		}
		byID := map[string]listenerwire.SessionInfo{}
		for _, row := range listed {
			byID[row.SessionID] = row
		}
		return byID
	}
	if row, listed := rows("?include=unresponsive")[lingering]; !listed || row.State != session.Unresponsive || row.LastSeen != entry.UpdatedAt {
		t.Errorf("GET /v1/sessions?include=unresponsive lists %s: %t, row %+v; want it unresponsive with last_seen %d", lingering, listed, row, entry.UpdatedAt)
	}
	if row, listed := rows("")[lingering]; listed {
		t.Errorf("GET /v1/sessions lists %+v, want no session that is not live", row)
	}
}
