package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func requireProbeFailureAskedAgain(t *testing.T, rig *knownSessionRig, wakes *natsgo.Subscription, target, cause string) {
	t.Helper()
	retried := func(what string, recorder *httptest.ResponseRecorder) {
		t.Helper()
		var refusal listenerwire.APIError
		decodeErr := json.Unmarshal(recorder.Body.Bytes(), &refusal)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || decodeErr != nil ||
			refusal.Code != listenerwire.CodeBusUnanswered || !strings.HasPrefix(refusal.Error, busUnansweredPrefix+": ") || !strings.Contains(refusal.Error, cause) {
			t.Errorf("%s: status %d, Retry-After %q, body %s (%v); want the retryable 503 of a bus that did not answer, code %q, naming %q",
				what, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), decodeErr, listenerwire.CodeBusUnanswered, cause)
		}
	}
	sent := httptest.NewRecorder()
	rig.mux.ServeHTTP(sent, sendRequest(t, target, nil))
	retried("a send to a session with no entry whose probe failed", sent)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
		t.Errorf("the send whose probe failed stored %d messages for %s, want none", held, target)
	}
	for _, query := range []string{"?include=unresponsive", "?include=stopped", "?include=unresponsive,stopped"} {
		retried("GET /v1/registry/"+target+query, rig.registryRoute(t, target, query))
	}
	listed := httptest.NewRecorder()
	rig.mux.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
	retried("GET /v1/sessions?include=unresponsive", listed)
	unselected := httptest.NewRecorder()
	rig.mux.ServeHTTP(unselected, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive&machine=another-machine", nil))
	if unselected.Code != http.StatusOK || strings.TrimSpace(unselected.Body.String()) != "[]" {
		t.Errorf("GET /v1/sessions?include=unresponsive&machine=another-machine, which no session without an entry matches: status %d, body %s; want 200 and no row", unselected.Code, unselected.Body.String())
	}
	if plain := rig.registryRoute(t, target, ""); plain.Code != http.StatusNotFound {
		t.Errorf("GET /v1/registry/%s, which probes nothing: status %d, body %s; want 404", target, plain.Code, plain.Body.String())
	}
	requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, target)
}

// A listener whose NATS user may not publish the probe cannot tell whether a session with no entry
// within the gone horizon runs, so every route that probes asks again
// (requireProbeFailureAskedAgain). The denial is the server's own, as in
// TestASendAnswersConnectedWhenTheListenerMayNotProbe, and the plugin, which would answer, is never
// asked.
func TestASessionWithNoEntryWhoseProbeIsDeniedIsAskedAgainInEveryRoute(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, listenerGrantConfig(bus.DeliverSubjectPrefix+">"), []string{"-js"}, false)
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
	wakes := subscribeWakes(t, testnats.Connect(t, uri))

	const denied = "ses_denied_probe_no_entry"
	rig.register(t, denied, deliveryModes(nil))
	rig.stop(t, denied)
	plugin := startSessionStandIn(t, uri, denied, answerDone)

	requireProbeFailureAskedAgain(t, rig, wakes, denied, "")
	if probed := plugin.probed.Load(); probed != 0 {
		t.Errorf("the plugin was probed %d times, so the publish was not denied", probed)
	}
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
// is answered the hand-off as a duplicate. A copy stored for the session between a send's lookup and
// its hand-off keeps the hand-off off the stream, since both take one message id. All of it holds
// with a message id key, which stores each id as a digest, as without one.
//
//nolint:paralleltest // silence is read only once the probe's one second (connectionProbeTimeout) has passed on the real clock, which the routes run on here.
func TestARetryUnderOneIdempotencyKeyKeepsTheDestinationItsFirstSendTook(t *testing.T) {
	t.Run("without a message id key", func(t *testing.T) { retryKeepsItsDestination(t, false) })
	t.Run("with a message id key", func(t *testing.T) {
		retryKeepsItsDestination(t, true, bus.WithEnvironment(keyedProofEnvironment(t)))
	})
}

func retryKeepsItsDestination(t *testing.T, digested bool, options ...bus.ConnectOption) {
	t.Helper()
	rig := newKnownSessionRig(t, append(options, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))...)
	if rig.harness.client.UsesKeyedMessageIDs() != digested {
		t.Fatalf("the listener's client uses a message id key: %t, want %t", !digested, digested)
	}
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	const storedFirst, handedFirst, storedBetween = "ses_one_key_stored_first", "ses_one_key_handed_first", "ses_one_key_stored_between"
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(storedFirst, "INFRA-301", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(handedFirst, "INFRA-302", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(storedBetween, "INFRA-303", "implementer"))
	plugins := map[string]*sessionStandIn{}
	for _, sessionID := range []string{storedFirst, handedFirst, storedBetween} {
		rig.register(t, sessionID, deliveryModes(nil))
		rig.stop(t, sessionID)
		plugins[sessionID] = startSessionStandIn(t, rig.url, sessionID, answerDone)
	}
	copies := func(t *testing.T, sessionID string) (stored, handed uint64) {
		t.Helper()
		handed, _ = handoffs(t, rig.harness.client, sessionID)
		return rig.storedOn(t, contracts.LegacyAgentSubject(sessionID)), handed
	}
	requireID := func(t *testing.T, subject, logical string) {
		t.Helper()
		stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the message on %s: %v", subject, err)
		}
		if id := stored.Header.Get(natsgo.MsgIdHdr); !digested && id != logical || digested && !bus.KeyedMessageID(id) {
			t.Fatalf("the message on %s is stored under %q; its logical id is %q", subject, id, logical)
		}
	}

	t.Run("answered, then silent", func(t *testing.T) {
		key := map[string]any{"idempotency_key": "one-key-stored-first"}
		first := rig.send(t, storedFirst, key)
		first.requireAnswer(t, "the first send, whose probe the plugin answers", sessionStateConnected, session.Unresponsive)
		if stored, handed := copies(t, storedFirst); stored != 1 || handed != 0 {
			t.Fatalf("the first send left %d stored copies and %d hand-offs, want the one stored copy", stored, handed)
		}
		requireID(t, contracts.LegacyAgentSubject(storedFirst), "envoy.caller.agent.ses_one_key_stored_first.one-key-stored-first:notifications.agent.ses_one_key_stored_first")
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
		requireID(t, listenerwire.LegionHandoffSubject("infra", handedFirst), "envoy.caller.agent.ses_one_key_handed_first.one-key-handed-first:notifications.agent.ses_one_key_handed_first")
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

	t.Run("silent, with a copy stored before the hand-off", func(t *testing.T) {
		key := map[string]any{"idempotency_key": "one-key-stored-between"}
		plugins[storedBetween].silent.Store(true)
		var between sendAnswer
		rig.deps.handoff.retain = func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
			plugins[storedBetween].silent.Store(false)
			between = rig.send(t, storedBetween, key)
			between.requireAnswer(t, "the send that lands before the hand-off, whose probe the plugin answers", sessionStateConnected, session.Unresponsive)
			return rig.harness.client.PublishRetained(ctx, subject, data, msgID)
		}
		sent := rig.send(t, storedBetween, key)
		if sent.status != http.StatusOK || sent.EventID != between.EventID || !strings.Contains(sent.raw, `"duplicate":true`) {
			t.Errorf("the send whose hand-off comes second: status %d, body %s; want 200, the stored copy %s as a duplicate", sent.status, sent.raw, between.EventID)
		}
		if stored, handed := copies(t, storedBetween); stored != 1 || handed != 0 {
			t.Errorf("one key left %d stored copies and %d hand-offs, want the stored copy alone", stored, handed)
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
	if row, listed := rig.sessionsRoute(t, "?include=unresponsive")[lingering]; !listed || row.State != session.Unresponsive || row.LastSeen != entry.UpdatedAt {
		t.Errorf("GET /v1/sessions?include=unresponsive lists %s: %t, row %+v; want it unresponsive with last_seen %d", lingering, listed, row, entry.UpdatedAt)
	}
	if row, listed := rig.sessionsRoute(t, "")[lingering]; listed {
		t.Errorf("GET /v1/sessions lists %+v, want no session that is not live", row)
	}
}

// Serial (listenerTestParallelism): it holds a wall-clock bound within a second or two of what it
// waits for: each read and send whose probe meets a silent subscriber answers after the probe's
// 1 s and inside the route's 3.5 s budget.
//
// A session with no entry within the gone horizon and a known-session record runs while a plugin
// of it answers the probe of its relay subject, and the send route, GET /v1/registry/<id> and GET
// /v1/sessions say so alike. A send to it answers state connected and recipient_state
// unresponsive with its record's last_seen, stores the message for it, hands nothing to its Legion
// daemon and raises no wake. The registry read asked with include=stopped or include=unresponsive
// answers it 200 with state unresponsive and the record's fields, and the list asked with
// include=unresponsive lists it so while the registry remembers its last heartbeat
// (session.LastSeenMemory), under the list's filters and its ids selector, and a limit counts and
// orders it among the sessions with an entry; each of those answers says it was built from the
// record (from_record). Only a probe that meets
// silence or no responders reads it stopped, as before: a silent subscriber on the relay subject,
// as an operator's natstail on notifications.> is, and nothing on it are each the 200 stopped with
// its wake, or the hand-off where the session's daemon answers, the registry's stopped answer, the
// 404 of include=unresponsive and no row of the list.
//
//nolint:paralleltest // it requires the reads and sends whose probe meets a silent subscriber to answer after the probe's 1 s connectionProbeTimeout and inside the 3.5 s sendRequestBudget. The routes are put back on the real clock, which the rig holds: the row measures the probe's 1 s on it, and the route's budget, the record's write and the hand-off's reads stay margins in this row. The listener client's own timers and its bound on an acknowledgement are held to the give-up (heldToTheGiveUp), so no bucket call or publish the row needs answered ends at a bound of the bus's on the machine's clock.
func TestASessionWithNoEntryRunsWhileItsPluginAnswersTheProbe(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	wakes := subscribeWakes(t, testnats.Connect(t, rig.url))

	const (
		answered      = "ses_no_entry_answered"
		answeredAgent = "ses_no_entry_answered_agent"
		silent        = "ses_no_entry_silent"
		silentAgent   = "ses_no_entry_silent_agent"
		unheld        = "ses_no_entry_unheld"
	)
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(answeredAgent, "INFRA-301", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(silentAgent, "INFRA-302", "implementer"))
	all := []string{answered, answeredAgent, silent, silentAgent, unheld}
	for _, sessionID := range all {
		rig.register(t, sessionID, map[string]any{
			"title":        "no entry: " + sessionID,
			"capabilities": []string{"aside", "btw"},
			"topics":       []string{"notifications.team.no-entry"},
		})
	}
	rig.clock.Advance(time.Minute)
	records := map[string]session.KnownSession{}
	for _, sessionID := range all {
		rig.stop(t, sessionID)
		if rig.deps.sessions.LastSeenEntry(context.Background(), sessionID).UpdatedAt == 0 {
			t.Fatalf("the session registry remembers no last heartbeat of %s after its stop", sessionID)
		}
		records[sessionID] = rig.record(t, sessionID)
	}
	for _, sessionID := range []string{answered, answeredAgent} {
		startSessionStandIn(t, rig.url, sessionID, answerDone)
	}
	var silentStandIns []*sessionStandIn
	for _, sessionID := range []string{silent, silentAgent} {
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		standIn.silent.Store(true)
		silentStandIns = append(silentStandIns, standIn)
	}
	forbidWake(t, wakes, wakeKindAgent, answered)
	forbidWake(t, wakes, wakeKindAgent, answeredAgent)

	t.Run("GET /v1/registry/<id>", func(t *testing.T) {
		for _, each := range []struct {
			sessionID string
			stopped   string
			asked     int
		}{
			{answered, string(session.Unresponsive), http.StatusOK},
			{silent, sessionStateStopped, http.StatusNotFound},
			{unheld, sessionStateStopped, http.StatusNotFound},
		} {
			t.Run(each.sessionID, func(t *testing.T) {
				record := records[each.sessionID]
				answer := rig.registryRoute(t, each.sessionID, "?include=stopped")
				if answer.Code != http.StatusOK {
					t.Fatalf("GET /v1/registry/%s?include=stopped: status %d, body %s; want 200", each.sessionID, answer.Code, answer.Body.String())
				}
				var info listenerwire.StoppedSessionInfo
				if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil {
					t.Fatalf("decode %s: %v", answer.Body.String(), err)
				}
				want := listenerwire.StoppedSessionInfo{
					SessionID:    each.sessionID,
					State:        each.stopped,
					LastSeen:     record.LastSeen,
					Title:        "no entry: " + each.sessionID,
					Capabilities: []string{"aside", "btw"},
					Topics:       record.Topics,
					FromRecord:   true,
				}
				if !reflect.DeepEqual(info, want) {
					t.Fatalf("GET /v1/registry/%s?include=stopped answers %+v, want %+v: %s", each.sessionID, info, want, answer.Body.String())
				}
				asked := rig.registryRoute(t, each.sessionID, "?include=unresponsive")
				if asked.Code != each.asked {
					t.Fatalf("GET /v1/registry/%s?include=unresponsive: status %d, body %s; want %d", each.sessionID, asked.Code, asked.Body.String(), each.asked)
				}
				if each.asked == http.StatusOK && !strings.Contains(asked.Body.String(), `"state":"unresponsive"`) {
					t.Fatalf("GET /v1/registry/%s?include=unresponsive answers %s, want state unresponsive", each.sessionID, asked.Body.String())
				}
				if plain := rig.registryRoute(t, each.sessionID, ""); plain.Code != http.StatusNotFound {
					t.Fatalf("GET /v1/registry/%s: status %d, body %s; want 404", each.sessionID, plain.Code, plain.Body.String())
				}
			})
		}
	})

	t.Run("GET /v1/sessions", func(t *testing.T) {
		for _, each := range []struct {
			query string
			want  []string
		}{
			{"?include=unresponsive", []string{answered, answeredAgent}},
			{"", nil},
			{"?include=unresponsive&ids=" + strings.Join([]string{answered, silent, unheld}, ","), []string{answered}},
			{"?include=unresponsive&title=" + answeredAgent, []string{answeredAgent}},
			{"?include=unresponsive&dir=/nowhere", nil},
		} {
			t.Run(each.query, func(t *testing.T) {
				listed := rig.sessionsRoute(t, each.query)
				for _, sessionID := range all {
					row, found := listed[sessionID]
					if found != slices.Contains(each.want, sessionID) {
						t.Fatalf("GET /v1/sessions%s lists %s: %t, want %t; rows %+v", each.query, sessionID, found, !found, listed)
					}
					if !found {
						continue
					}
					record := records[sessionID]
					if row.State != session.Unresponsive || row.Title != record.Title || row.LastSeen != record.LastSeen ||
						!reflect.DeepEqual(row.Capabilities, []string{"aside", "btw"}) || !reflect.DeepEqual(row.Topics, record.Topics) || !row.FromRecord {
						t.Fatalf("GET /v1/sessions%s lists %+v, want %s unresponsive with its record's title, capabilities, topics and last_seen %d, marked as built from its record",
							each.query, row, sessionID, record.LastSeen)
					}
				}
			})
		}
	})

	t.Run("GET /v1/sessions with a limit", func(t *testing.T) {
		const (
			first, last = "ses_entry", "ses_z_entry"
			subagent    = "build (@Scout subagent)"
			registered  = "the-machine-of-the-entries"
		)
		for sessionID, title := range map[string]string{first: subagent, last: "the last"} {
			rig.register(t, sessionID, map[string]any{"title": title, "host": registered, "topics": []string{"notifications.team.with-entry"}})
		}
		const asked = "?include=unresponsive"
		for _, each := range []struct {
			query string
			want  []string
			total int
		}{
			{asked, []string{first, answered, answeredAgent, last}, noTotal},
			{asked + "&limit=1", []string{first}, 4},
			{asked + "&limit=2", []string{first, answered}, 4},
			{asked + "&limit=3", []string{first, answered, answeredAgent}, 4},
			{asked + "&limit=4", []string{first, answered, answeredAgent, last}, 4},
			{"?limit=2", []string{first, last}, 2},
			{asked + "&limit=1&subagents=false", []string{answered}, 3},
			{asked + "&limit=1&exclude_ids=" + first + "," + answered, []string{answeredAgent}, 2},
			{asked + "&limit=4&machine=" + registered, []string{first, last}, 2},
			{asked + "&limit=1&title=" + answeredAgent, []string{answeredAgent}, 1},
			{asked + "&limit=1&ids=" + strings.Join([]string{last, answered, silent}, ","), []string{answered}, 2},
		} {
			t.Run(each.query, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions"+each.query, nil))
				if page := sessionPageOf(t, recorder.Result(), "/v1/sessions"+each.query); !slices.Equal(page.ids, each.want) || page.total != each.total {
					t.Errorf("GET /v1/sessions%s lists %v with total %d, want %v and total %d: the rows of sessions with no entry count and sort like the others",
						each.query, page.ids, page.total, each.want, each.total)
				}
			})
		}
	})

	t.Run("POST /v1/messages/send", func(t *testing.T) {
		for _, sessionID := range []string{answered, answeredAgent} {
			t.Run(sessionID, func(t *testing.T) {
				sent := rig.send(t, sessionID, nil)
				sent.requireAnswer(t, "a send to "+sessionID+", whose plugin answers the probe", sessionStateConnected, session.Unresponsive)
				if sent.Recipient != sessionID || sent.LastSeen != records[sessionID].LastSeen {
					t.Fatalf("the send to %s answers %s, want recipient %s and its record's last_seen %d", sessionID, sent.raw, sessionID, records[sessionID].LastSeen)
				}
				if held := rig.storedOn(t, contracts.LegacyAgentSubject(sessionID)); held != 1 {
					t.Fatalf("the stream holds %d messages for %s, want the one the send stored", held, sessionID)
				}
				if count, data := handoffs(t, rig.harness.client, sessionID); count != 0 {
					t.Fatalf("the send to %s, whose plugin answers the probe, was handed to its daemon: %s", sessionID, data)
				}
			})
		}

		for _, sessionID := range []string{silent, unheld} {
			t.Run(sessionID, func(t *testing.T) {
				stopped := rig.send(t, sessionID, nil)
				stopped.requireAnswer(t, "a send to "+sessionID+", whose probe nothing answers", sessionStateStopped, session.Gone)
				if held := rig.storedOn(t, contracts.LegacyAgentSubject(sessionID)); held != 1 {
					t.Fatalf("the stream holds %d messages for %s, want the one the send stored", held, sessionID)
				}
				awaitWake(t, wakes, wakeKindAgent, sessionID)
			})
		}

		t.Run(silentAgent, func(t *testing.T) {
			handed := rig.send(t, silentAgent, nil)
			if handed.status != http.StatusOK || handed.Recipient != silentAgent || handed.State != "" || handed.RecipientState != string(session.Gone) {
				t.Fatalf("a send to the Legion agent %s, whose relay subscriber is silent: status %d, body %s; want 200 handed off to its daemon",
					silentAgent, handed.status, handed.raw)
			}
			if count, data := handoffs(t, rig.harness.client, silentAgent); count != 1 {
				t.Fatalf("the stream holds %d hand-offs for %s, want 1; the last: %s", count, silentAgent, data)
			}
			if held := rig.storedOn(t, contracts.LegacyAgentSubject(silentAgent)); held != 0 {
				t.Fatalf("the stream holds %d messages for %s, whose send was handed off, want none", held, silentAgent)
			}
		})

		requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, answered)
		requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, answeredAgent)
	})

	for _, standIn := range silentStandIns {
		if standIn.probed.Load() == 0 {
			t.Fatal("a silent subscriber heard no probe, so no answer above met its silence")
		}
	}
}

func TestTheListNamesASessionItHadNoTimeToProbeUnresponsive(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	fake := clocktest.New(time.Unix(0, 0))
	rig.deps.clock = fake
	ids := make([]string, listProbeConcurrency+2)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_silent_%03d", i)
	}
	registerScoped(t, rig.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, ids...)
	var probing atomic.Int32
	rig.deps.probeRequest = func(ctx context.Context, subject, _ string, _ natsgo.Header) (*natsgo.Msg, error) {
		probing.Add(1)
		<-ctx.Done()
		return nil, fmt.Errorf("bus: request to %q: %w: %w", subject, bus.ErrNoReply, ctx.Err())
	}

	answered := serveInBackground(rig.mux, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive&ids="+strings.Join(ids, ","), nil))
	testwait.Eventually(t, "the first probes to wait for a reply", func() bool { return probing.Load() == listProbeConcurrency })
	fake.Advance(connectionProbeTimeout)
	recorder := testwait.Receive(t, "the list", answered)
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("the list: status %d, body %s (%v); want 200 and rows", recorder.Code, recorder.Body.String(), err)
	}
	listed := make([]string, 0, len(rows))
	for _, row := range rows {
		listed = append(listed, row.SessionID)
		if row.State != session.Unresponsive || !row.FromRecord {
			t.Errorf("the list answers %+v, want it unresponsive and marked as built from its record", row)
		}
	}
	if want := ids[listProbeConcurrency:]; !slices.Equal(listed, want) {
		t.Errorf("the list names %v, want %v: the sessions that it had no time to probe, and none whose probe met silence for the whole second", listed, want)
	}
}

func TestTheListNamesASessionWhoseProbeAReconnectHeldBackUnresponsive(t *testing.T) {
	t.Parallel()
	const target = "ses_silent_to_a_late_probe"
	rig := keyedRig(t)
	registerScoped(t, rig.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, target)
	standIn := startSessionStandIn(t, rig.url, target, answerDone)
	standIn.silent.Store(true)
	proxy := testnats.StartProxy(t, rig.url)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	fake := clocktest.New(time.Unix(0, 0))
	rig.deps.clock, rig.deps.client = fake, client
	proxy.Cut()
	testwait.Eventually(t, "the listener to lose its connection", func() bool { return !client.Connected() })

	path := "/v1/sessions?include=unresponsive&ids=" + target
	answered := serveInBackground(rig.mux, httptest.NewRequest(http.MethodGet, path, nil))
	fake.AwaitArmedCountAt(t, "the list's second and the probe's own", fake.Now().Add(connectionProbeTimeout), 2)
	proxy.Restore()
	testwait.Eventually(t, "the probe to reach "+target+" once the listener is connected again", func() bool { return standIn.probed.Load() == 1 })
	if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the listener's connection after the probe: %v", err)
	}
	fake.Advance(connectionProbeTimeout)
	recorder := testwait.Receive(t, "the list", answered)
	requireStatus(t, recorder, http.StatusOK, "GET "+path)
	if row, found := listed(t, recorder)[target]; !found || row.State != session.Unresponsive || !row.FromRecord {
		t.Errorf("GET %s answers %s, want %s unresponsive from its record: its probe went out late in the list's second, so its silence does not say that it stopped",
			path, recorder.Body.String(), target)
	}
}

// A copy held for a session with no entry whose plugin answers takes a slot of the deferral cap
// for its wait, as every message this listener holds back does (unplaceableDeferralCap): past the
// cap it is held no longer, and is acknowledged as a skip with the cap's WARN, written once, its
// copy left to the session's consumer, with no hand-off and no wake. That holds at a first
// delivery, whose WARN the wait for the record writes, and at a redelivery whose slot another
// message took meanwhile, whose WARN the hold writes. The control is one slot under the cap, where
// the same copy is sent back for another wait at its redelivery.
func TestTheDurableHoldsACopyForARunningSessionOnlyWithinTheDeferralCap(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, target string, preload int) (unplaceableDeliveryRun, *unplaceableDeferrals, *ackWatch) {
		t.Helper()
		harness := unplaceableHarness(t)
		startSessionStandIn(t, testnats.URL(t), target, answerDone)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		held := newUnplaceableDeferrals(capWait)
		preloadDeferrals(t, held, preload)
		cfg.deferredUnplaceable = held
		acks := watchHarnessAcks(t)
		return startUnplaceableDelivery(t, harness, cfg, target), held, acks
	}

	t.Run("past the cap the copy is acknowledged as a skip", func(t *testing.T) {
		t.Parallel()
		const target = "ses_running_cap_reached"
		run, held, acks := start(t, target, unplaceableDeferralCap)
		if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
			t.Fatalf("the handler sent %s to the delivery of a running session's copy past the cap, want an acknowledgement", answer)
		}
		logs := run.harness.logs.String()
		if refused := linesIn(logs, agentWaitUnheldLine, map[string]any{"session_id": target, "reason": "deferral_cap", "level": "WARN"}); len(refused) != 1 {
			t.Fatalf("want one WARN %q naming %s and the cap, got %d:\n%s", agentWaitUnheldLine, target, len(refused), logs)
		}
		if got := held.size(); got != unplaceableDeferralCap {
			t.Fatalf("the set holds %d slots, want the %d it started with - a copy held no longer takes no slot", got, unplaceableDeferralCap)
		}
		body := metricsBody(t, run.harness)
		if got := counterValue(t, body, nakedCounter); got != -1 {
			t.Fatalf("%s = %d, want no series at all - the copy is never sent back:\n%s", nakedCounter, got, body)
		}
		if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
			t.Fatalf("%s = %d, want 1:\n%s", deliveredSeries("skipped"), got, body)
		}
		if got := counterValue(t, body, deliveredSeries("wake_reported")); got != -1 {
			t.Fatalf("%s = %d, want no series at all - the session runs:\n%s", deliveredSeries("wake_reported"), got, body)
		}
		if count, data := handoffs(t, run.harness.client, target); count != 0 {
			t.Fatalf("the stream holds %d hand-offs for %s, whose plugin answers, want none; the last: %s", count, target, data)
		}
	})

	t.Run("a redelivery past the cap is acknowledged as a skip", func(t *testing.T) {
		t.Parallel()
		const target = "ses_running_cap_reached_later"
		run, held, acks := start(t, target, unplaceableDeferralCap-1)
		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		held.release(run.seq)
		if !held.take(math.MaxUint64 - unplaceableDeferralCap) {
			t.Fatal("another message could not take the slot the copy gave back")
		}
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the handler sent %s to the redelivery of a running session's copy past the cap, want an acknowledgement", second)
		}
		logs := run.harness.logs.String()
		if refused := linesIn(logs, agentWaitUnheldLine, map[string]any{"session_id": target, "reason": "deferral_cap", "level": "WARN"}); len(refused) != 1 {
			t.Fatalf("want one WARN %q naming %s and the cap, got %d:\n%s", agentWaitUnheldLine, target, len(refused), logs)
		}
		body := metricsBody(t, run.harness)
		if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
			t.Fatalf("%s = %d, want 1:\n%s", deliveredSeries("skipped"), got, body)
		}
		if got := counterValue(t, body, deliveredSeries("wake_reported")); got != -1 {
			t.Fatalf("%s = %d, want no series at all - the session runs:\n%s", deliveredSeries("wake_reported"), got, body)
		}
	})

	t.Run("one slot under the cap the copy waits again (control)", func(t *testing.T) {
		t.Parallel()
		run, held, acks := start(t, "ses_running_cap_last_slot", unplaceableDeferralCap-1)
		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.waited(capWait) {
			t.Fatalf("the handler sent %s to the redelivery in the last slot, want another wait of %s", second, capWait)
		}
		if got := held.size(); got != unplaceableDeferralCap {
			t.Fatalf("the set holds %d slots while the copy waits, want the cap of %d", got, unplaceableDeferralCap)
		}
	})
}

// A keyed send handed to a stopped Legion agent's daemon keeps that destination after the agent's
// session registers again: a retry under the same key finds an entry standing, and is answered the
// hand-off as a duplicate, as the first send was, not the 503 of a stored copy it cannot read, and
// nothing is stored for the session.
func TestAKeyedRetryAfterTheSessionRegistersAgainIsAnsweredItsHandOff(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	const agent = "ses_keyed_handed_then_registered"
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-303", "implementer"))
	rig.register(t, agent, deliveryModes(nil))
	rig.stop(t, agent)
	key := map[string]any{"idempotency_key": "keyed-handed-then-registered"}
	handedOff := func(t *testing.T, what string, answer sendAnswer) {
		t.Helper()
		if answer.status != http.StatusOK || answer.Recipient != agent || answer.State != "" || answer.RecipientState != string(session.Gone) {
			t.Fatalf("%s: status %d, body %s; want 200 handed off to the agent's daemon", what, answer.status, answer.raw)
		}
	}
	handedOff(t, "the first send, whose probe meets no responders", rig.send(t, agent, key))
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want 1; the last: %s", count, agent, data)
	}

	rig.register(t, agent, deliveryModes(nil))
	retry := rig.send(t, agent, key)
	handedOff(t, "the retry once the session registered again", retry)
	if !strings.Contains(retry.raw, `"duplicate":true`) {
		t.Errorf("the retry answers %s, want the hand-off as a duplicate", retry.raw)
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(agent)); held != 0 {
		t.Errorf("the stream holds %d messages for %s, whose message was handed off, want none", held, agent)
	}
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Errorf("the stream holds %d hand-offs for %s, want the first send's alone; the last: %s", count, agent, data)
	}
}

// An operator's tail on notifications.> holds every relay subject and answers no probe, so each
// session with no entry the list probes is silent for the probe's whole second, and more of them
// than the list probes at once (listProbeConcurrency) cannot all be heard. The list's probes end
// one probe's second after they start, so it answers within Dispatch's roster window (2 s from
// before Dispatch's request, routeRosterTimeout in internal/dispatch/api). A session in the first
// batch whose probe met silence for that second stopped, and is no row. One after the first batch,
// whose probe that second cut or left unsent, is listed unresponsive, since nobody knows that it
// stopped. A session whose plugin answers in the first batch is listed. That holds for the whole
// list and for a query of the 200 ids the ids selector takes.
//
//nolint:paralleltest // its silent probes each wait out connectionProbeTimeout's 1 s on the real clock, and the list's answer is timed against Dispatch's 2 s on it.
func TestTheListAnswersWholeWhenItsBoundCutsSilentProbes(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	const answering = "ses_list_cut_aaa_answers"
	silent := make([]string, listenerwire.MaxSessionQueryIDs-1)
	for i := range silent {
		silent[i] = fmt.Sprintf("ses_list_cut_silent_%03d", i)
	}
	all := append([]string{answering}, silent...)
	for _, sessionID := range all {
		if err := rig.harness.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Title: "cut"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
	}
	registerScoped(t, rig.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, all...)
	rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
	startSessionStandIn(t, rig.url, answering, answerDone)
	tail := testnats.Connect(t, rig.url)
	if _, err := tail.Subscribe(bus.DeliverSubjectPrefix+"*", func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("subscribe the silent tail: %v", err)
	}
	if err := tail.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent tail: %v", err)
	}

	const dispatchRosterWindow = 2 * time.Second
	for _, query := range []string{"?include=unresponsive", "?include=unresponsive&ids=" + strings.Join(all, ",")} {
		started := time.Now()
		listed := rig.sessionsRoute(t, query)
		if took := time.Since(started); took >= dispatchRosterWindow {
			t.Errorf("GET /v1/sessions%.40s… answered after %s, past Dispatch's roster window of %s", query, took, dispatchRosterWindow)
		}
		if row, found := listed[answering]; !found || row.State != session.Unresponsive {
			t.Errorf("GET /v1/sessions%.40s… lists %s: %t, row %+v; want it unresponsive", query, answering, found, row)
		}
		for i, sessionID := range all[1:] {
			row, found := listed[sessionID]
			if heardSilence := i+1 < listProbeConcurrency; heardSilence == found || found && row.State != session.Unresponsive {
				t.Fatalf("GET /v1/sessions%.40s… lists %s: %t, row %+v; want a row, and an unresponsive one, only where the list had no time for its probe (from number %d on, this is %d)", query, sessionID, found, row, listProbeConcurrency, i+1)
			}
		}
	}
}

// A session with no entry whose plugin answers runs, and a send naming a delivery mode is judged by
// its record's capabilities as every send to a session with no entry is (recordDeliveryModeVerdict):
// a record that holds none takes any mode, so the steer is stored and answered as the rule reads
// the session, connected and unresponsive, and Dispatch resolves the same target
// (access.AdvertisesDelivery). A record that holds capabilities refuses a mode it lacks, with the 403
// naming it. Each session's plugin answers the send's probe, so each is read running.
func TestASendToARunningSessionWithNoEntryIsJudgedByItsRecordsCapabilities(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	const (
		modeless   = "ses_record_running_no_capabilities"
		declared   = "ses_record_running_btw_only"
		steerFrame = `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`
	)
	rig.register(t, modeless, nil)
	rig.register(t, declared, map[string]any{"capabilities": []string{"btw"}})
	plugins := map[string]*sessionStandIn{}
	for _, sessionID := range []string{modeless, declared} {
		rig.stop(t, sessionID)
		plugins[sessionID] = startSessionStandIn(t, rig.url, sessionID, answerDone)
	}

	rig.send(t, modeless, map[string]any{"payload": steerFrame}).requireAnswer(t, "a steer send to the running session whose record holds no capabilities", sessionStateConnected, session.Unresponsive)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(modeless)); held != 1 {
		t.Fatalf("the stream holds %d messages for %s, want the steer", held, modeless)
	}
	refused := rig.send(t, declared, map[string]any{"payload": steerFrame})
	if want := "session " + declared + " does not advertise steer"; refused.status != http.StatusForbidden || refused.Error != want {
		t.Fatalf("a steer send to the running session whose record holds btw alone: status %d, body %s; want 403 %q", refused.status, refused.raw, want)
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(declared)); held != 0 {
		t.Fatalf("the refused steer stored %d messages for %s, want none", held, declared)
	}
	for sessionID, plugin := range plugins {
		if probed := plugin.probed.Load(); probed != 1 {
			t.Errorf("the plugin of %s was probed %d times, want once by its send", sessionID, probed)
		}
	}

	const switched = "ses_steered_then_btw_only"
	keyed := map[string]any{"payload": steerFrame, "idempotency_key": "steer-once"}
	rig.register(t, switched, deliveryModes(nil))
	if first := rig.send(t, switched, keyed); first.status != http.StatusOK {
		t.Fatalf("control: the keyed steer to a session that takes it: status %d, body %s; want 200", first.status, first.raw)
	}
	rig.register(t, switched, map[string]any{"capabilities": []string{"btw"}})
	if another := rig.send(t, switched, map[string]any{"payload": steerFrame}); another.status != http.StatusForbidden {
		t.Fatalf("control: another steer once the session takes btw alone: status %d, body %s; want 403", another.status, another.raw)
	}
	if repeat := rig.send(t, switched, keyed); repeat.status != http.StatusOK || !strings.Contains(repeat.raw, `"duplicate":true`) {
		t.Errorf("the repeat of the stored steer once the session takes btw alone: status %d, body %s; want 200 for the stored copy", repeat.status, repeat.raw)
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(switched)); held != 1 {
		t.Errorf("the stream holds %d messages for %s, want the first steer alone", held, switched)
	}
}

// connected_only asks for a session that takes the message now, so a model or effort switch is
// never stored to apply at an unknown later time. A running session with no entry whose record
// declares no delivery mode - no capabilities at all, or only capabilities that are no mode, such
// as ["send", "subscribe"] (listenerwire.DeclaresDeliveryMode) - takes no mode now, so
// connected_only refuses it 409 with nothing stored, as it refuses a stopped one. The controls are
// the same sends to running sessions whose records declare a mode: each is stored and answered
// connected and unresponsive.
func TestAConnectedOnlySendToARunningSessionWithNoEntryWhoseRecordDeclaresNoModeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	const steerFrame = `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`
	for _, row := range []struct {
		session      string
		registration map[string]any
		send         map[string]any
		refused      bool
	}{
		{"ses_connected_only_no_capabilities", nil, map[string]any{"payload": steerFrame, "connected_only": true}, true},
		{"ses_connected_only_send_subscribe", map[string]any{"capabilities": []string{"send", "subscribe"}}, map[string]any{"connected_only": true}, true},
		{"ses_connected_only_steer", deliveryModes(nil), map[string]any{"payload": steerFrame, "connected_only": true}, false},
		{"ses_connected_only_aside_btw", map[string]any{"capabilities": []string{"aside", "btw"}}, map[string]any{"connected_only": true}, false},
	} {
		rig.register(t, row.session, row.registration)
		rig.stop(t, row.session)
		startSessionStandIn(t, rig.url, row.session, answerDone)

		answer := rig.send(t, row.session, row.send)
		held := rig.storedOn(t, contracts.LegacyAgentSubject(row.session))
		if row.refused {
			if answer.status != http.StatusConflict || answer.Error != "the session is stopped" || held != 0 {
				t.Errorf("a connected_only send to the running session %s whose record declares no mode: status %d, body %s, %d messages stored; want 409 %q with nothing stored", row.session, answer.status, answer.raw, held, "the session is stopped")
			}
			continue
		}
		answer.requireAnswer(t, "a connected_only send to the running session "+row.session+" whose record declares a mode", sessionStateConnected, session.Unresponsive)
		if held != 1 {
			t.Errorf("the stream holds %d messages for %s, want the send", held, row.session)
		}
	}
}

// A probe that was never published heard nothing, so it is a probe that failed, never silence, in
// probeRelaySubject and in every caller of it, whatever its error says of its bound: one made while
// this listener's connection reconnects, whose wait for the connection ends at the probe's own
// bound under an error that names the reconnect and that bound together (bus.ErrReconnecting beside
// context.DeadlineExceeded), and one whose window ended before its publish
// (bus.ErrWindowEndedBeforePublish beside context.DeadlineExceeded). Only a probe the server
// accepted and nothing answered is silence (bus.ErrNoReply). Every route that probes asks again
// (requireProbeFailureAskedAgain). A reconnect the list's own probe second ends is a failed probe
// too, never a probe that second cut. The durable's redelivery logs the failed probe and, within
// the deferral cap, sends the copy back for another wait, with no hand-off and no wake; a copy that
// cannot wait, past the cap or with no wait to take, loses nothing, and is decided as one for a
// stopped session, whose wake it reports here. A live connection cannot be made to fail a probe on
// cue between a route's other reads and its probe, so the probe's own request answers the error
// (probeRequest).
func TestAProbeThatWasNeverPublishedIsAskedAgainInEveryRoute(t *testing.T) {
	t.Parallel()
	for _, cause := range []struct {
		name, slug string
		err        func(ctxErr error) error
		names      string
	}{
		{"made while the connection reconnects", "reconnecting", func(ctxErr error) error {
			return fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, ctxErr)
		}, bus.ErrReconnecting.Error()},
		{"whose window ended before its publish", "unsent", func(ctxErr error) error {
			return fmt.Errorf("bus: the window ended before the probe was published: %w: %w", ctxErr, bus.ErrWindowEndedBeforePublish)
		}, "the window ended before the probe was published"},
	} {
		t.Run(cause.name, func(t *testing.T) {
			t.Parallel()
			failed := func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
				return nil, cause.err(context.DeadlineExceeded)
			}

			t.Run("probeRelaySubject and the routes", func(t *testing.T) {
				t.Parallel()
				rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
				budgetsUntilTheDeadline(t, rig.deps)
				rig.deps.clock = heldToTheGiveUp(t)
				rig.deps.wakes = newRigWakeReporter(t, rig.url)
				wakes := subscribeWakes(t, testnats.Connect(t, rig.url))
				target := "ses_probe_" + cause.slug
				rig.register(t, target, deliveryModes(nil))
				rig.stop(t, target)
				rig.deps.probeRequest = failed

				if heard, err := probeRelaySubject(t.Context(), rig.deps.clk(), rig.deps.client, failed, target); heard != relayFailed || err == nil || !strings.Contains(err.Error(), cause.names) {
					t.Errorf("probeRelaySubject of a probe %s heard %d with %v, want the failed probe naming %q", cause.name, heard, err, cause.names)
				}
				requireProbeFailureAskedAgain(t, rig, wakes, target, cause.names)
			})

			if cause.slug == "reconnecting" {
				t.Run("the list, whose probe waits out the reconnect until its probe second ends", func(t *testing.T) {
					t.Parallel()
					rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
					rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
					budgetsUntilTheDeadline(t, rig.deps)
					const target = "ses_list_probe_while_reconnecting"
					rig.register(t, target, deliveryModes(nil))
					rig.stop(t, target)
					rig.deps.probeRequest = func(ctx context.Context, _, _ string, _ natsgo.Header) (*natsgo.Msg, error) {
						<-ctx.Done()
						return nil, cause.err(ctx.Err())
					}
					listed := httptest.NewRecorder()
					rig.mux.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
					if listed.Code != http.StatusServiceUnavailable || listed.Header().Get("Retry-After") != "1" || !strings.Contains(listed.Body.String(), cause.names) {
						t.Errorf("GET /v1/sessions?include=unresponsive whose probe waited out the reconnect: status %d, Retry-After %q, body %s; want the retryable 503 naming the reconnect",
							listed.Code, listed.Header().Get("Retry-After"), listed.Body.String())
					}
				})
			}

			t.Run("the durable", func(t *testing.T) {
				t.Parallel()
				target := "ses_durable_probe_" + cause.slug
				harness := unplaceableHarness(t)
				acks := watchHarnessAcks(t)
				cfg := harness.config
				cfg.unplaceableRetryWindow = capWait
				cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
				cfg.probeRequest = failed
				run := startUnplaceableDelivery(t, harness, cfg, target)

				first := acks.answer(t, run.consumer, run.seq, 1)
				if !first.waited(capWait) {
					t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
				}
				acks.redeliverNow(t, first)
				if second := acks.answer(t, run.consumer, run.seq, 2); !second.waited(capWait) {
					t.Fatalf("the handler sent %s to the redelivery whose probe was never published, want another wait of %s", second, capWait)
				}
				logs := harness.logs.String()
				unprobed := linesIn(logs, "listener could not probe the session's relay subject",
					map[string]any{"session_id": target, "delivery_status": "probe_unread", "level": "WARN"})
				if len(unprobed) != 1 || !strings.Contains(fmt.Sprint(unprobed[0]["error"]), cause.names) {
					t.Fatalf("want one WARN naming %q, got %v:\n%s", cause.names, unprobed, logs)
				}
				if lines := deliveryRecords(t, logs, "listener agent wake reported"); len(lines) != 0 {
					t.Fatalf("%d wake lines for a session the durable could not probe, want none:\n%s", len(lines), logs)
				}
				if count, data := handoffs(t, harness.client, target); count != 0 {
					t.Fatalf("the stream holds %d hand-offs for %s, which the durable could not probe, want none; the last: %s", count, target, data)
				}
			})

			wokenAtOnce := func(t *testing.T, target string, configure func(*listenerDeliveryHandlerConfig)) {
				t.Helper()
				harness := unplaceableHarness(t)
				wakes := agentWakeProbe(t, harness)
				acks := watchHarnessAcks(t)
				cfg := harness.config
				cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
				cfg.probeRequest = failed
				configure(&cfg)
				run := startUnplaceableDelivery(t, harness, cfg, target)

				if first := acks.answer(t, run.consumer, run.seq, 1); !first.acknowledged() {
					t.Fatalf("the handler sent %s to a delivery that cannot wait whose probe was never published, want the acknowledgement of a reported wake", first)
				}
				body := metricsBody(t, harness)
				if got := counterValue(t, body, deliveredSeries("skipped")); got != -1 {
					t.Fatalf("%s = %d, want no series at all - a copy the durable could not probe is never skipped:\n%s", deliveredSeries("skipped"), got, body)
				}
				if got := counterValue(t, body, deliveredSeries("wake_reported")); got != 1 {
					t.Fatalf("%s = %d, want 1:\n%s", deliveredSeries("wake_reported"), got, body)
				}
				awaitWake(t, wakes, wakeKindAgent, target)
				logs := harness.logs.String()
				unprobed := linesIn(logs, "listener could not probe the session's relay subject",
					map[string]any{"session_id": target, "delivery_status": "probe_unread", "level": "WARN"})
				if len(unprobed) != 1 || !strings.Contains(fmt.Sprint(unprobed[0]["error"]), cause.names) {
					t.Fatalf("want one WARN naming %q, got %v:\n%s", cause.names, unprobed, logs)
				}
			}

			t.Run("the durable past the deferral cap", func(t *testing.T) {
				t.Parallel()
				wokenAtOnce(t, "ses_durable_probe_"+cause.slug+"_cap", func(cfg *listenerDeliveryHandlerConfig) {
					cfg.unplaceableRetryWindow = capWait
					preloadDeferrals(t, cfg.deferredUnplaceable, unplaceableDeferralCap)
				})
			})

			t.Run("the durable with no wait to take", func(t *testing.T) {
				t.Parallel()
				wokenAtOnce(t, "ses_durable_probe_"+cause.slug+"_no_wait", func(cfg *listenerDeliveryHandlerConfig) {
					cfg.unplaceableRetryWindow = 0
				})
			})
		})
	}
}

func sendKeyedMarkedByDispatch(t *testing.T, mux *http.ServeMux, principal, target, role, key string) markedSendAnswer {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"target_session": target, "role": role, "source": "dispatch", "message": "what did the review find?", "idempotency_key": key,
	})
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON("/v1/messages/send", string(encoded))
	request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	answer := markedSendAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the marked send's answer %s: %v", answer.raw, err)
	}
	return answer
}

func keyedRig(t *testing.T) *knownSessionRig {
	t.Helper()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	return rig
}

// A keyed retry first finds what its key stored, before its role's claim can move it. Dispatch's
// send marked with a role, aimed at the role's stopped Legion agent while the role's claim names
// it, is handed to the agent's daemon by the session route. Once the reaper removes the claim and
// the agent's plugin answers again, the same send would reach the role route, which would hand the
// message off on the role token: the lookup answers it the first hand-off as a duplicate first, the
// stream still holds that one hand-off, nothing is kept on the role's kept lane, and nothing is
// stored on the agent's subject.
func TestAKeyedMarkedSendKeepsItsHandOffOnceItsRolesClaimIsReaped(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	const agent = "ses_keyed_marked_claim_reaped"
	entry := legionAgentEntry(agent, "INFRA-207", "reviewer")
	withLegionAgent(t, rig.deps, entry)
	rig.register(t, agent, nil)
	rig.stop(t, agent)
	claimRoles(t, rig.deps.registry, agent, entry.RoleToken)
	const key = "keyed-marked-claim-reaped"
	handedOff := func(what string, answer markedSendAnswer) {
		t.Helper()
		if answer.status != http.StatusOK || answer.Recipient != agent || answer.State != "" || answer.RecipientState != string(session.Gone) || answer.Kept {
			t.Fatalf("%s: status %d, body %s; want 200 handed off to %s with no state and nothing kept", what, answer.status, answer.raw, agent)
		}
	}

	handedOff("the first send, while the claim names the stopped agent", sendKeyedMarkedByDispatch(t, rig.mux, principal, agent, entry.RoleToken, key))
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want 1; the last: %s", count, agent, data)
	}
	if sweep, err := rig.deps.registry.ReapRoleClaims(context.Background(), func(string) bool { return false }, rig.deps.sessions.TTL(), 0); err != nil || sweep.Reaped != 1 {
		t.Fatalf("reap the stopped agent's claim = %+v, %v; want one claim reaped", sweep, err)
	}
	startSessionStandIn(t, rig.url, agent, answerDone)

	retry := sendKeyedMarkedByDispatch(t, rig.mux, principal, agent, entry.RoleToken, key)
	handedOff("the retry once the claim is reaped and the plugin answers", retry)
	if !strings.Contains(retry.raw, `"duplicate":true`) {
		t.Errorf("the retry answers %s, want the first hand-off as a duplicate", retry.raw)
	}
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Errorf("the stream holds %d hand-offs for %s, want the first send's alone; the last: %s", count, agent, data)
	}
	assertNothingKept(t, rig.harness.client, entry.RoleToken)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(agent)); held != 0 {
		t.Errorf("the stream holds %d messages for %s, whose message was handed off, want none", held, agent)
	}
}

// One keyed message takes one message id whichever route hands it off (placeSessionCopy), so the
// lookup finds a hand-off the role route made too. Dispatch's send marked with a role, aimed at the
// role's stopped Legion agent while no claim of the role stands, is handed off by the role route on
// the role token. Once the claim names the agent again, the same send would reach the session
// route, which hands it off for the agent: it is answered the first hand-off as a duplicate
// instead, and the stream still holds that one hand-off. A role route that handed off under an id
// of its own path would leave the lookup nothing to find, and the session route a second hand-off.
func TestAKeyedMarkedSendHandedOffByTheRoleRouteKeepsItsHandOffOnceTheClaimNamesTheAgent(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	const agent = "ses_keyed_marked_role_route_first"
	entry := legionAgentEntry(agent, "INFRA-208", "reviewer")
	withLegionAgent(t, rig.deps, entry)
	rig.register(t, agent, nil)
	rig.stop(t, agent)
	const key = "keyed-marked-role-route-first"
	handedOff := func(what string, answer markedSendAnswer) {
		t.Helper()
		if answer.status != http.StatusOK || answer.Recipient != agent || answer.State != "" || answer.RecipientState != string(session.Gone) || answer.Kept {
			t.Fatalf("%s: status %d, body %s; want 200 handed off to %s with no state and nothing kept", what, answer.status, answer.raw, agent)
		}
	}

	handedOff("the first send, while no claim of the role stands", sendKeyedMarkedByDispatch(t, rig.mux, principal, agent, entry.RoleToken, key))
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want 1; the last: %s", count, agent, data)
	}
	claimRoles(t, rig.deps.registry, agent, entry.RoleToken)

	retry := sendKeyedMarkedByDispatch(t, rig.mux, principal, agent, entry.RoleToken, key)
	handedOff("the retry once the claim names the agent", retry)
	if !strings.Contains(retry.raw, `"duplicate":true`) {
		t.Errorf("the retry answers %s, want the first hand-off as a duplicate", retry.raw)
	}
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Errorf("the stream holds %d hand-offs for %s, want the first send's alone; the last: %s", count, agent, data)
	}
}

// A keyed retry whose copy the session's agent subject holds reads no role claim, since the lookup
// has fixed its destination. Dispatch's send marked with a role, aimed at the running no-entry
// session the role's claim names, is stored for that session. Once the claim record turns
// unreadable, the same send is still answered the stored copy as a duplicate with the session's
// state, and the stream holds that one copy; a route that read the claim first would answer the
// retry the 500 of an unreadable claim.
func TestAKeyedMarkedRepeatOfAStoredCopyReadsNoRoleClaim(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	const target, role, key = "ses_keyed_marked_repeat_claim_unread", "reviewer", "keyed-marked-repeat-claim-unread"
	rig.register(t, target, deliveryModes(nil))
	rig.stop(t, target)
	startSessionStandIn(t, rig.url, target, answerDone)
	claimRoles(t, rig.deps.registry, target, role)
	stored := func(what string, answer markedSendAnswer) {
		t.Helper()
		if answer.status != http.StatusOK || answer.Recipient != target || answer.State != sessionStateConnected || answer.RecipientState != string(session.Unresponsive) || answer.Kept {
			t.Fatalf("%s: status %d, body %s; want 200 stored for %s, connected and unresponsive", what, answer.status, answer.raw, target)
		}
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 1 {
			t.Fatalf("%s: the stream holds %d messages for %s, want the one copy", what, held, target)
		}
	}

	stored("the first send, while the claim names the session", sendKeyedMarkedByDispatch(t, rig.mux, principal, target, role, key))
	if _, err := registryRoleKV(t, rig.deps.registry).Put(role, []byte(`{"holder_session_id":7}`)); err != nil {
		t.Fatalf("store an unreadable claim record of %s: %v", role, err)
	}

	retry := sendKeyedMarkedByDispatch(t, rig.mux, principal, target, role, key)
	stored("the retry once the claim record is unreadable", retry)
	if !strings.Contains(retry.raw, `"duplicate":true`) {
		t.Errorf("the retry answers %s, want the stored copy as a duplicate", retry.raw)
	}
}

// A keyed retry finds its hand-off before the mode check. A stopped Legion agent whose record
// declares btw alone is handed a keyed steer through its daemon, since a stopped session's record
// refuses no mode before its hand-off. Once its plugin answers, the identical retry is answered
// that hand-off as a duplicate, not the 403 a running session's record gives a mode it lacks, and
// nothing is stored for the session.
func TestAKeyedRetryOfAHandOffIsAnsweredItBeforeTheModeCheck(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const agent = "ses_keyed_handed_btw_only"
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-304", "implementer"))
	rig.register(t, agent, map[string]any{"capabilities": []string{"btw"}})
	rig.stop(t, agent)
	steer := map[string]any{"idempotency_key": "keyed-handed-steer", "payload": `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`}
	handedOff := func(what string, answer sendAnswer) {
		t.Helper()
		if answer.status != http.StatusOK || answer.Recipient != agent || answer.State != "" || answer.RecipientState != string(session.Gone) {
			t.Fatalf("%s: status %d, body %s; want 200 handed off to the agent's daemon", what, answer.status, answer.raw)
		}
	}
	handedOff("the first steer, whose probe meets no responders", rig.send(t, agent, steer))

	startSessionStandIn(t, rig.url, agent, answerDone)
	retry := rig.send(t, agent, steer)
	handedOff("the retry once the plugin answers", retry)
	if !strings.Contains(retry.raw, `"duplicate":true`) {
		t.Errorf("the retry answers %s, want the hand-off as a duplicate", retry.raw)
	}
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Errorf("the stream holds %d hand-offs for %s, want the first steer's alone; the last: %s", count, agent, data)
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(agent)); held != 0 {
		t.Errorf("the stream holds %d messages for %s, want none", held, agent)
	}
}

// The key's lookup leaves nothing behind, so a first keyed send a check refuses stores nothing and
// its retry is refused the same way, never answered as stored: a keyed steer to a running session
// with no entry whose record declares btw alone is the 403 naming the mode both times.
func TestAKeyedSendACheckRefusesStoresNothingAndItsRetryIsRefusedAlike(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const declared = "ses_keyed_refused_btw_only"
	rig.register(t, declared, map[string]any{"capabilities": []string{"btw"}})
	rig.stop(t, declared)
	startSessionStandIn(t, rig.url, declared, answerDone)
	steer := map[string]any{"idempotency_key": "keyed-refused-steer", "payload": `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`}
	want := "session " + declared + " does not advertise steer"
	for _, attempt := range []string{"the first send", "its retry"} {
		refused := rig.send(t, declared, steer)
		if refused.status != http.StatusForbidden || refused.Error != want {
			t.Fatalf("%s: status %d, body %s; want 403 %q", attempt, refused.status, refused.raw, want)
		}
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(declared)); held != 0 {
			t.Fatalf("%s left %d messages for %s, want none", attempt, held, declared)
		}
	}
}

// A repeat of a key whose copy the session's agent subject holds keeps that copy, and the probe
// that follows the lookup only words the answer's state. While the probe fails, the repeat is the
// retryable 503 and the stream still holds the one copy; once the plugin answers again, the repeat
// is 200 with the session's true state, connected and unresponsive, the copy as a duplicate, and
// still one copy.
func TestAKeyedRepeatOfAStoredCopyIsWordedByItsProbeAndStoresNoSecond(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const running = "ses_keyed_repeat_stored"
	rig.register(t, running, deliveryModes(nil))
	rig.stop(t, running)
	startSessionStandIn(t, rig.url, running, answerDone)
	key := map[string]any{"idempotency_key": "keyed-repeat-stored"}
	one := func(what string) {
		t.Helper()
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(running)); held != 1 {
			t.Fatalf("%s: the stream holds %d messages for %s, want the one copy", what, held, running)
		}
	}
	rig.send(t, running, key).requireAnswer(t, "the first send", sessionStateConnected, session.Unresponsive)
	one("after the first send")

	rig.deps.probeRequest = func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
		return nil, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded)
	}
	failed := rig.send(t, running, key)
	if failed.status != http.StatusServiceUnavailable || !strings.Contains(failed.raw, bus.ErrReconnecting.Error()) {
		t.Fatalf("the repeat whose probe fails: status %d, body %s; want the retryable 503 naming the probe's failure", failed.status, failed.raw)
	}
	one("after the repeat whose probe failed")

	rig.deps.probeRequest = nil
	answered := rig.send(t, running, key)
	answered.requireAnswer(t, "the repeat whose probe the plugin answers", sessionStateConnected, session.Unresponsive)
	if !strings.Contains(answered.raw, `"duplicate":true`) {
		t.Errorf("the repeat answers %s, want the stored copy as a duplicate", answered.raw)
	}
	one("after the repeat whose probe the plugin answers")
}

// A refused stream publish still reaches core subscribers, so neither lookup may use the agent
// subject. The marker follows each send on the listener's connection and shares the observer's
// channel, proving that every earlier publish has been read without a quiet-time assumption.
func TestAKeyedFirstSendAndRepeatKeepTheirEmptyLookupsOffTheAgentSubject(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const target = "ses_keyed_core_lookup"
	rig.register(t, target, deliveryModes(nil))
	rig.stop(t, target)
	startSessionStandIn(t, rig.url, target, answerDone)
	agent := contracts.LegacyAgentSubject(target)
	lane := bus.ExceptionTopicPrefix + agent
	barrier := bus.DeliverSubject("ses_keyed_core_lookup_marker")
	observer := testnats.Connect(t, rig.url)
	messages := make(chan *natsgo.Msg, 16)
	for _, subject := range []string{agent, lane, barrier} {
		if _, err := observer.ChanSubscribe(subject, messages); err != nil {
			t.Fatalf("subscribe on %s: %v", subject, err)
		}
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the observer's subscriptions: %v", err)
	}
	key := map[string]any{"idempotency_key": "keyed-core-lookup"}
	for i, attempt := range []string{"the first send", "its repeat"} {
		answer := rig.send(t, target, key)
		answer.requireAnswer(t, attempt, sessionStateConnected, session.Unresponsive)
		if err := rig.harness.client.Connection().Publish(barrier, []byte(attempt)); err != nil {
			t.Fatalf("publish the marker after %s: %v", attempt, err)
		}
		copies, lookups := 0, 0
		for {
			msg := testwait.Receive(t, "the marker after "+attempt, messages)
			if msg.Subject == barrier {
				if string(msg.Data) != attempt {
					t.Fatalf("marker %q, want %q", msg.Data, attempt)
				}
				break
			}
			if msg.Subject == lane {
				lookups++
				if len(msg.Data) != 0 || msg.Header.Get(natsgo.MsgRollup) != "envoy-lookup" {
					t.Errorf("%s: lookup has body %q and headers %v; want an empty invalid-rollup publish", attempt, msg.Data, msg.Header)
				}
				continue
			}
			copies++
			var item contracts.Envelope
			if err := json.Unmarshal(msg.Data, &item); err != nil || item.EventID != answer.EventID {
				t.Errorf("%s: agent subscriber received %q, %v; want only the stored envelope %s", attempt, msg.Data, err, answer.EventID)
			}
		}
		wantCopies := []int{1, 0}[i]
		if copies != wantCopies || lookups != 1 {
			t.Errorf("%s: core subscriber received %d agent messages and %d exception-lane lookups; want %d and 1", attempt, copies, lookups, wantCopies)
		}
	}
}

func TestAKeyedRepeatAfterItsRunningSessionStopsKeepsOneCopyAndRaisesOneWake(t *testing.T) {
	t.Parallel()
	rig := keyedRig(t)
	const target = "ses_keyed_running_then_stopped"
	rig.register(t, target, deliveryModes(nil))
	rig.stop(t, target)
	plugin := startSessionStandIn(t, rig.url, target, answerDone)
	wakes := subscribeWakes(t, testnats.Connect(t, rig.url))
	key := map[string]any{"idempotency_key": "keyed-running-then-stopped"}
	rig.send(t, target, key).requireAnswer(t, "the first send to the running session", sessionStateConnected, session.Unresponsive)
	awaitNoWakeInFlight(t, rig.deps.wakes)
	if got := storedWakeCount(t, rig.harness.client); got != 0 {
		t.Fatalf("the first send stored %d wake reports, want none", got)
	}

	plugin.close()
	awaitNoRelaySubscriber(t, rig.url, target)
	repeat := rig.send(t, target, key)
	repeat.requireAnswer(t, "the repeat after the session stopped", sessionStateStopped, session.Gone)
	if !strings.Contains(repeat.raw, `"duplicate":true`) {
		t.Errorf("the repeat answers %s, want the stored copy as a duplicate", repeat.raw)
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 1 {
		t.Errorf("the stream holds %d message copies, want the first send's alone", held)
	}
	awaitNoWakeInFlight(t, rig.deps.wakes)
	if got := storedWakeCount(t, rig.harness.client); got != 1 {
		t.Fatalf("the repeat left %d wake reports, want exactly one", got)
	}
	awaitWake(t, wakes, wakeKindAgent, target)
	requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, target)
}
