package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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
	wakes := subscribeWakes(t, testnats.Connect(t, uri))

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
// (session.LastSeenMemory), under the list's filters and its ids selector. Only a probe that meets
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
	// The clean stops move each record's last_seen past its last heartbeat, so an answer that
	// names the record's last_seen names the stop.
	rig.clock.Advance(time.Minute)
	records := map[string]session.KnownSession{}
	for _, sessionID := range all {
		rig.stop(t, sessionID)
		if rig.deps.sessions.LastSeen(sessionID) == 0 {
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
						!reflect.DeepEqual(row.Capabilities, []string{"aside", "btw"}) || !reflect.DeepEqual(row.Topics, record.Topics) {
						t.Fatalf("GET /v1/sessions%s lists %+v, want %s unresponsive with its record's title, capabilities, topics and last_seen %d",
							each.query, row, sessionID, record.LastSeen)
					}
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
// before Dispatch's request, routeRosterTimeout in internal/dispatch/api): a session whose probe
// that second cut, or left unsent, is the row it would be with no probe, which lists no session
// with no entry, and a session whose plugin answers in the first batch is listed. That holds for
// the whole list and for a query of the 200 ids the ids selector takes.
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
		for _, sessionID := range silent {
			if row, found := listed[sessionID]; found {
				t.Fatalf("GET /v1/sessions%.40s… lists %+v, whose probe met silence or was cut", query, row)
			}
		}
	}
}

// A session with no entry whose plugin answers runs, and a send naming a delivery mode is judged by
// its record's capabilities as every send to a session with no entry is (recordDeliveryModeVerdict):
// a record that holds none takes any mode, so the steer is stored and answered as the rule reads
// the session, connected and unresponsive, and Dispatch resolves the same target
// (advertisesDelivery). A record that holds capabilities refuses a mode it lacks, with the 403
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
	if want := "session " + declared + " (a checked session) does not advertise steer"; refused.status != http.StatusForbidden || refused.Error != want {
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
}

// connected_only asks for a session that takes the message now, so a model or effort switch is
// never stored to apply at an unknown later time. A running session with no entry whose record
// declares no delivery mode takes every mode by that record (recordDeliveryModeVerdict), so
// connected_only refuses it 409 with nothing stored, as it refuses a stopped one. The control is
// the same send to a running session whose record declares the mode: it is stored and answered
// connected and unresponsive.
func TestAConnectedOnlySendToARunningSessionWithNoEntryWhoseRecordDeclaresNoModeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	const (
		modeless   = "ses_connected_only_no_capabilities"
		declared   = "ses_connected_only_steer"
		steerFrame = `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`
	)
	rig.register(t, modeless, nil)
	rig.register(t, declared, deliveryModes(nil))
	for _, sessionID := range []string{modeless, declared} {
		rig.stop(t, sessionID)
		startSessionStandIn(t, rig.url, sessionID, answerDone)
	}

	refused := rig.send(t, modeless, map[string]any{"payload": steerFrame, "connected_only": true})
	if refused.status != http.StatusConflict || refused.Error != "the session is stopped" {
		t.Fatalf("a connected_only steer to the running session whose record declares no mode: status %d, body %s; want 409 %q", refused.status, refused.raw, "the session is stopped")
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(modeless)); held != 0 {
		t.Fatalf("the refused send stored %d messages for %s, want none", held, modeless)
	}
	rig.send(t, declared, map[string]any{"payload": steerFrame, "connected_only": true}).requireAnswer(t, "a connected_only steer to the running session whose record declares steer", sessionStateConnected, session.Unresponsive)
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(declared)); held != 1 {
		t.Fatalf("the stream holds %d messages for %s, want the steer", held, declared)
	}
}

// A probe made while this listener's connection reconnects sends nothing: nats.go's wait for the
// connection ends at the probe's own bound, or at the end of the list's probe second, under an
// error that names the reconnect and that bound together (bus.ErrReconnecting beside
// context.DeadlineExceeded). That is a probe that failed, never silence and never a probe the
// list's second cut, in probeRelaySubject and in every caller of it: the send is the retryable 503
// with Retry-After: 1, with nothing stored or woken, and so are GET /v1/registry/<id> asked with
// include=unresponsive or include=stopped and GET /v1/sessions?include=unresponsive. The durable's
// redelivery logs the failed probe and, within the deferral cap, sends the copy back for another
// wait, with no hand-off and no wake; a copy that cannot wait, past the cap or with no wait to
// take, loses nothing, and is decided as one for a stopped session, whose wake it reports here. A
// live connection cannot be made to reconnect on cue between a route's other reads and its probe,
// so the probe's own request answers that error (probeRequest).
func TestAProbeMadeWhileTheConnectionReconnectsIsAskedAgainInEveryRoute(t *testing.T) {
	t.Parallel()
	reconnecting := func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
		return nil, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded)
	}
	retried := func(t *testing.T, what string, recorder *httptest.ResponseRecorder) {
		t.Helper()
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
			!strings.HasPrefix(recorder.Body.String(), `{"error":"`+busUnansweredPrefix+`: `) || !strings.Contains(recorder.Body.String(), bus.ErrReconnecting.Error()) {
			t.Errorf("%s: status %d, Retry-After %q, body %s; want the retryable 503 naming the reconnect",
				what, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
	}

	t.Run("probeRelaySubject and the routes", func(t *testing.T) {
		t.Parallel()
		rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		budgetsUntilTheDeadline(t, rig.deps)
		rig.deps.clock = heldToTheGiveUp(t)
		rig.deps.wakes = newRigWakeReporter(t, rig.url)
		wakes := subscribeWakes(t, testnats.Connect(t, rig.url))
		const target = "ses_probe_while_reconnecting"
		rig.register(t, target, deliveryModes(nil))
		rig.stop(t, target)
		rig.deps.probeRequest = reconnecting

		if heard, err := probeRelaySubject(t.Context(), rig.deps.clk(), rig.deps.client, reconnecting, target); heard != relayFailed || !errors.Is(err, bus.ErrReconnecting) {
			t.Errorf("probeRelaySubject while the connection reconnects heard %d with %v, want the failed probe naming %v", heard, err, bus.ErrReconnecting)
		}
		sent := httptest.NewRecorder()
		rig.mux.ServeHTTP(sent, sendRequest(t, target, nil))
		retried(t, "a send to a session with no entry probed while the connection reconnects", sent)
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
			t.Errorf("the send stored %d messages for %s, want none", held, target)
		}
		for _, query := range []string{"?include=unresponsive", "?include=stopped"} {
			retried(t, "GET /v1/registry/"+target+query, rig.registryRoute(t, target, query))
		}
		listed := httptest.NewRecorder()
		rig.mux.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
		retried(t, "GET /v1/sessions?include=unresponsive", listed)
		requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, target)
	})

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
			return nil, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, ctx.Err())
		}
		listed := httptest.NewRecorder()
		rig.mux.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
		retried(t, "GET /v1/sessions?include=unresponsive whose probe waited out the reconnect", listed)
	})

	t.Run("the durable", func(t *testing.T) {
		t.Parallel()
		const target = "ses_durable_probe_while_reconnecting"
		harness := unplaceableHarness(t)
		acks := watchHarnessAcks(t)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
		cfg.probeRequest = reconnecting
		run := startUnplaceableDelivery(t, harness, cfg, target)

		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.waited(capWait) {
			t.Fatalf("the handler sent %s to the redelivery whose probe met a reconnect, want another wait of %s", second, capWait)
		}
		logs := harness.logs.String()
		unprobed := linesIn(logs, "listener could not probe the session's relay subject",
			map[string]any{"session_id": target, "delivery_status": "probe_unread", "level": "WARN"})
		if len(unprobed) != 1 || !strings.Contains(fmt.Sprint(unprobed[0]["error"]), bus.ErrReconnecting.Error()) {
			t.Fatalf("want one WARN naming the failed probe's reconnect, got %v:\n%s", unprobed, logs)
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
		cfg.probeRequest = reconnecting
		configure(&cfg)
		run := startUnplaceableDelivery(t, harness, cfg, target)

		if first := acks.answer(t, run.consumer, run.seq, 1); !first.acknowledged() {
			t.Fatalf("the handler sent %s to a delivery that cannot wait whose probe met a reconnect, want the acknowledgement of a reported wake", first)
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
		if len(unprobed) != 1 || !strings.Contains(fmt.Sprint(unprobed[0]["error"]), bus.ErrReconnecting.Error()) {
			t.Fatalf("want one WARN naming the failed probe's reconnect, got %v:\n%s", unprobed, logs)
		}
	}

	t.Run("the durable past the deferral cap", func(t *testing.T) {
		t.Parallel()
		wokenAtOnce(t, "ses_durable_probe_while_reconnecting_cap", func(cfg *listenerDeliveryHandlerConfig) {
			cfg.unplaceableRetryWindow = capWait
			preloadDeferrals(t, cfg.deferredUnplaceable, unplaceableDeferralCap)
		})
	})

	t.Run("the durable with no wait to take", func(t *testing.T) {
		t.Parallel()
		wokenAtOnce(t, "ses_durable_probe_while_reconnecting_no_wait", func(cfg *listenerDeliveryHandlerConfig) {
			cfg.unplaceableRetryWindow = 0
		})
	})
}
