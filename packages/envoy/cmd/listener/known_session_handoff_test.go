package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// legionAgentEntry is the registry's entry for a phase worker of the Legion project infra.
func legionAgentEntry(sessionID, issue, role string) legionagents.Entry {
	return legionagents.Entry{
		SessionID: sessionID, LegionProject: "infra", Issue: issue, Role: role,
		RoleToken: legionclaim.RoleToken("infra", issue, role), Title: "Legion " + role + " · " + issue,
		Harness: "omp", StartedAt: "2026-10-26T03:00:00Z",
	}
}

// putLegionAgent writes entry to the Legion agent registry, as the daemon writes it.
func putLegionAgent(t *testing.T, agents *legionagents.Store, entry legionagents.Entry) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := agents.Put(ctx, entry); err != nil {
		t.Fatalf("record %s: %v", entry.SessionID, err)
	}
}

// stateAnswering writes the project infra's answering record, as the daemon writes it.
func stateAnswering(t *testing.T, agents *legionagents.Store, answering bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: answering, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project's answering is %t: %v", answering, err)
	}
}

// withLegionAgent puts a Legion agent registry on d holding entry, states that the project infra
// answers, and puts the hand-off on d over the registry as main wires it. The registry opens with
// opts after WithReplicas(1) (handoffRegistryOptions for a row whose registry reads must not end on
// the store's own bounds). It answers the registry, so a test can write the entry or the project's
// flag again.
func withLegionAgent(t *testing.T, d *listenerDeps, entry legionagents.Entry, opts ...legionagents.Option) *legionagents.Store {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), d.client.Conn, append([]legionagents.Option{legionagents.WithReplicas(1)}, opts...)...)
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	putLegionAgent(t, agents, entry)
	stateAnswering(t, agents, true)
	wrapped := newLegionAgentRegistry(agents)
	d.legionAgents = wrapped
	d.handoff = &legionHandoff{client: d.client, registry: d.registry, sessions: d.sessions, agents: wrapped, logger: logging.New("known-session-handoff")}
	d.delivery.handoff = d.handoff
	return agents
}

// The case #2643 made a 200 stopped, for a Legion agent: a phase worker that stopped, whose
// session left no entry within the gone horizon and whose known-session record the store still
// holds, under a project that last said it answers. A send to it is handed to its daemon ahead of
// that record, which would store the message for a session that runs again, while the daemon
// answers it now from the agent's own conversation: 200 with the agent as recipient and no state,
// one hand-off on notifications.legion.infra.agents.<session> carrying the send, and nothing stored
// on the agent's own subject.
//
// The controls are the same send under each thing that turns the hand-off away, each then
// answered as main answers a session only the known-session store holds, and none handed off: a
// connected_only send is the 409 that stores nothing, since a daemon answering in the agent's
// place is not the agent connected; a send that carried "handoff": false, and one to a project
// that last said answering: false, are stored for the session and answered stopped.
func TestASendToAStoppedLegionAgentTheKnownStoreHoldsIsHandedToItsDaemon(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const agent = "ses_known_stopped_impl"
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
	rig.register(t, agent, nil)
	rig.stop(t, agent)
	rig.record(t, agent)
	subject := contracts.LegacyAgentSubject(agent)
	requireHandoffs := func(want uint64, after string) {
		t.Helper()
		if count, data := handoffs(t, rig.harness.client, agent); count != want {
			t.Fatalf("after %s the stream holds %d hand-offs for %s, want %d; the last: %s", after, count, agent, want, data)
		}
	}
	requireStored := func(want uint64, after string) {
		t.Helper()
		if held := rig.storedOn(t, subject); held != want {
			t.Fatalf("after %s the stream holds %d messages on %s, want %d", after, held, subject, want)
		}
	}

	handed := rig.send(t, agent, nil)
	if handed.status != http.StatusOK || handed.Recipient != agent || handed.State != "" {
		t.Fatalf("a send to the stopped Legion agent %s the known-session store holds: status %d, body %s; want 200 handed off to its daemon, recipient %s and no state",
			agent, handed.status, handed.raw, agent)
	}
	requireHandoffs(1, "the send")
	_, data := handoffs(t, rig.harness.client, agent)
	if wire := decodeHandoff(t, data); wire.TargetSession != agent || wire.OriginalTopic != subject || wire.Project != "infra" {
		t.Fatalf("the stored hand-off is %+v, want the send's topic handed to %s under the project infra", wire, agent)
	}
	requireStored(0, "the send handed off")

	refused := rig.send(t, agent, map[string]any{"connected_only": true})
	if refused.status != http.StatusConflict || refused.raw != `{"error":"the session is stopped"}`+"\n" {
		t.Fatalf("a connected_only send to the stopped Legion agent %s: status %d, body %s; want 409 the session is stopped",
			agent, refused.status, refused.raw)
	}
	requireHandoffs(1, "the connected_only send")
	requireStored(0, "the connected_only send")

	optedOut := rig.send(t, agent, map[string]any{"handoff": false})
	optedOut.requireAnswer(t, "a send to the stopped Legion agent that carried \"handoff\": false", sessionStateStopped, session.Gone)
	requireHandoffs(1, "the send that opted out")
	requireStored(1, "the send that opted out")

	stateAnswering(t, agents, false)
	notAnswering := rig.send(t, agent, nil)
	notAnswering.requireAnswer(t, "a send to the stopped Legion agent of a project that said answering: false", sessionStateStopped, session.Gone)
	requireHandoffs(1, "the send to a project that does not answer")
	requireStored(2, "the send to a project that does not answer")
}

func TestAStoredSendThatOptedOutIsNotHandedOffAfterItsWait(t *testing.T) {
	t.Parallel()
	t.Run("without an idempotency key", func(t *testing.T) { testStoredSendHandoff(t, true, "") })
	t.Run("with an idempotency key", func(t *testing.T) { testStoredSendHandoff(t, true, "send-opt-out") })
}

func TestAStoredSendWithoutAnOptOutIsHandedOffAfterItsWait(t *testing.T) {
	t.Parallel()
	testStoredSendHandoff(t, false, "")
}

func testStoredSendHandoff(t *testing.T, optedOut bool, key string) {
	t.Helper()
	rig := newKnownSessionRig(t)
	const target = "ses_waiting_legion_agent"
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(target, "INFRA-204", "implementer"))
	rig.register(t, target, nil)
	rig.stop(t, target)
	rig.record(t, target)

	var fields map[string]any
	if optedOut {
		fields = map[string]any{"handoff": false}
	} else {
		// Store the same send without an opt-out by having the project start
		// answering only after the HTTP request. At the durable both projects answer.
		stateAnswering(t, agents, false)
	}
	if key != "" {
		fields["idempotency_key"] = key
	}
	answer := rig.send(t, target, fields)
	answer.requireAnswer(t, "the send before the listener's durable decides it", sessionStateStopped, session.Gone)
	if !optedOut {
		stateAnswering(t, agents, true)
	}
	requireStoredAgentDecision(t, rig.harness, *rig.deps.delivery, target, answer.EventID, !optedOut)
}

func TestAKeptRoleMarkedSendThatOptedOutIsNotHandedOffAfterItsWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		extra map[string]any
		want  bool
	}{
		{name: "explicit opt-out", extra: map[string]any{"handoff": false}, want: false},
		{name: "absent opt-out", want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			const target = "ses_waiting_legion_role"
			const principal = "system:serviceaccount:dispatch:example-dispatch"
			useDispatchPrincipal(rig.deps, principal)
			entry := legionAgentEntry(target, "INFRA-204", "implementer")
			agents := withLegionAgent(t, rig.deps, entry)
			if row.want {
				stateAnswering(t, agents, false)
			}
			fields := map[string]any{"role": entry.RoleToken, "source": "dispatch"}
			for k, v := range row.extra {
				fields[k] = v
			}
			request := sendRequest(t, target, fields)
			request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, request)
			answer := readSendAnswer(t, recorder)
			if answer.status != http.StatusAccepted {
				t.Fatalf("the role-marked send answered %d %s, want 202 kept", answer.status, answer.raw)
			}
			assertStoredHandoffHeader(t, rig.deps.client, bus.KeptRoleSubject(entry.RoleToken), !row.want)

			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, target, entry.RoleToken, nil)
			cfg := *rig.deps.delivery
			if err := drainKeptRole(testwait.Context(t), cfg, entry.RoleToken, cfg.now); err != nil {
				t.Fatalf("forward the kept role-marked send: %v", err)
			}
			testwait.Eventually(t, "the kept message to reach the target's subject and the drain to finish", func() bool {
				return cfg.roleKeepDrains.idle(entry.RoleToken) && rig.storedOn(t, contracts.LegacyAgentSubject(target)) == 1
			})
			rig.stop(t, target)
			if row.want {
				stateAnswering(t, agents, true)
			}
			// Another listener can decide the stored forward: it has not cached the drain's
			// delivery outcome. Both read the hand-off opt-out from the stored message alone.
			observer := newListenerDeliveryHarnessOn(t, rig.deps.client)
			observer.config.handoff = cfg.handoff
			requireStoredAgentDecision(t, observer, observer.config, target, answer.EventID, row.want)
		})
	}
}

// requireStoredAgentDecision waits for the real durable to acknowledge the message and
// requires exactly one NAK before the decision. It checks the daemon's subject and the
// decision log, not the header.
func requireStoredAgentDecision(t *testing.T, harness listenerDeliveryHarness, cfg listenerDeliveryHandlerConfig, target, eventID string, wantHandoff bool) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(target)
	client := harness.client
	stored, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the copy stored for %s: %v", target, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil || item.EventID != eventID {
		t.Fatalf("the stream stored event %q for %s (%v), want %q", item.EventID, target, err, eventID)
	}
	if count, _ := handoffs(t, client, target); count != 0 {
		t.Fatalf("the stream holds %d hand-offs before the durable decides the stored send", count)
	}

	handoff := *cfg.handoff
	handoff.logger = cfg.logger
	cfg.handoff = &handoff
	const agentWait = 100 * time.Millisecond
	cfg.unplaceableRetryWindow = agentWait
	cfg.deferredUnplaceable = newUnplaceableDeferrals(agentWait)
	consumer := startUnplaceableDurable(t, harness, jetStreamDeliveryHandler(cfg), target, subject)
	awaitDurableState(t, client, consumer, 0, stored.Sequence)
	logs := harness.logs.String()
	if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != 1 {
		t.Fatalf("the durable sent the message back %d times, want its one wait:\n%s", got, logs)
	}
	const handoffLine = "listener handed a message to its legion daemon"
	handed := recordsFor(deliveryRecords(t, logs, handoffLine), target)
	count, data := handoffs(t, client, target)
	if wantHandoff {
		if count != 1 || len(handed) != 1 || handed[0].EventID != eventID {
			t.Fatalf("after its wait the stored send produced %d hand-offs and %d hand-off lines, want one of each for %s:\n%s", count, len(handed), eventID, logs)
		}
		wire := decodeHandoff(t, data)
		var envelope contracts.Envelope
		if err := json.Unmarshal(wire.Envelope, &envelope); err != nil || envelope.EventID != eventID || wire.TargetSession != target {
			t.Fatalf("the daemon got %s (%v), want event %s for %s", data, err, eventID, target)
		}
		return
	}
	if count != 0 || len(handed) != 0 {
		t.Fatalf("after its wait the stored opt-out send was handed off: %d daemon messages, %d %q lines\n%s", count, len(handed), handoffLine, logs)
	}
	wakes := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), target)
	if len(wakes) != 1 || wakes[0].EventID != eventID {
		t.Fatalf("the durable did not report one wake for %s after its wait:\n%s", eventID, logs)
	}
}

func assertStoredHandoffHeader(t *testing.T, client *bus.Client, subject string, optedOut bool) bus.StoredMessage {
	t.Helper()
	msg, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	var want string
	if optedOut {
		want = "false"
	}
	if got := msg.Header.Get("Envoy-Handoff"); got != want {
		t.Fatalf("the stored copy on %s has Envoy-Handoff %q, want %q", subject, got, want)
	}
	return msg
}

// markedSendAnswer is one marked send's answer as the tests below read it: the status and raw
// body, and the fields of a hand-off's 200 and of a keep's 202.
type markedSendAnswer struct {
	status int
	raw    string

	EventID        string `json:"event_id"`
	Recipient      string `json:"recipient"`
	RecipientState string `json:"recipient_state"`
	State          string `json:"state"`
	Kept           bool   `json:"kept"`
	KeptUntil      int64  `json:"kept_until"`
}

// sendMarkedByDispatch sends one message to target marked with role through the /v1 routes mux
// holds, as Dispatch's send for a route to role arrives behind apiAuth: from principal, which the
// routes' deps name as Dispatch's (useDispatchPrincipal) and the request's context carries as
// apiAuth verified it (withVerifiedPrincipal), with Dispatch's own source and no source session.
func sendMarkedByDispatch(t *testing.T, mux *http.ServeMux, principal, target, role, message string) markedSendAnswer {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"target_session": target, "role": role, "source": "dispatch", "message": message,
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

// Dispatch marks a role's message with the role when it sends it to the session it pinned for the
// role, and its recheck of that session before the send names no registry redirect once the
// listener holds the session's known-session record, as it does for 30 days after the session
// stopped. So a mention or a message for a Legion role with no live holder reaches the send route
// marked, aimed at the role's stopped newest session, with no claim of the role standing. The send
// route offers it to the role's daemon on the role token (handOffOrKeepRoleSend): 200 with that
// session as recipient and no state, one hand-off carrying the role token, nothing kept on the
// role's kept lane, and nothing stored on the session's own subject.
//
// The control is the same send once the project says it does not answer: no daemon answers for the
// role's agent, and the send names no source session, so nothing is kept and it is refused 404
// with the outcome role_no_source_session (handOffOrKeepRoleSend), as a role publish that names
// none is, and nothing more is handed off.
func TestADispatchSendMarkedWithAStoppedRoleIsHandedToItsDaemon(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	const agent = "ses_finished_role_marked"
	stopped := legionAgentEntry(agent, "INFRA-206", "reviewer")
	role := stopped.RoleToken
	agents := withLegionAgent(t, rig.deps, stopped)
	rig.register(t, agent, nil)
	rig.stop(t, agent)
	rig.record(t, agent)
	client := rig.harness.client
	subject := contracts.LegacyAgentSubject(agent)

	handed := sendMarkedByDispatch(t, rig.mux, principal, agent, role, "what did the review find?")
	if handed.status != http.StatusOK || handed.Recipient != agent || handed.State != "" || handed.Kept {
		t.Fatalf("a send marked with the role %s to its stopped newest session: status %d, body %s; want 200 handed off to %s with no state and nothing kept",
			role, handed.status, handed.raw, agent)
	}
	stored, data := handoffs(t, client, agent)
	if stored != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want 1", stored, agent)
	}
	if wire := decodeHandoff(t, data); wire.TargetSession != agent || wire.RoleToken != role || wire.OriginalTopic != subject || wire.Project != "infra" {
		t.Fatalf("the stored hand-off is %+v, want the send to %s handed off on the role token %s under the project infra", wire, agent, role)
	}
	assertNothingKept(t, client, role)
	if held := rig.storedOn(t, subject); held != 0 {
		t.Fatalf("the stream holds %d messages on %s, want none: the send was handed off", held, subject)
	}

	stateAnswering(t, agents, false)
	refused := sendMarkedByDispatch(t, rig.mux, principal, agent, role, "are you back?")
	if refused.status != http.StatusNotFound || !strings.Contains(refused.raw, "nothing was kept, because the send names no source_session") {
		t.Fatalf("control: the same send once the project does not answer: status %d, body %s; want 404 saying nothing was kept because the send names no source_session",
			refused.status, refused.raw)
	}
	assertNothingKept(t, client, role)
	if count, _ := handoffs(t, client, agent); count != 1 {
		t.Fatalf("control: the stream holds %d hand-offs for %s, want only the send's while its project answered", count, agent)
	}
}

// A send handed to a stopped Legion agent's daemon answers recipient_state gone, whether it named
// the agent's session (sendHandler) or carried the mark of a role whose newest session the agent
// is (handOffOrKeepRoleSend): a hand-off takes only a session with no entry within the gone
// horizon, which listenerwire.SendResponse names gone, and both paths answer with the one answer
// (handedOffSendResponse). Each is 200 with the agent as recipient and no state, and the stream
// holds one hand-off for each. Before, the marked send's answer left recipient_state out, which
// @legion/envoy-client reads as live.
func TestAHandedOffSendAnswersItsRecipientGoneOnBothSendPaths(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const principal = "system:serviceaccount:dispatch:example-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	const agent = "ses_handed_off_gone"
	stopped := legionAgentEntry(agent, "INFRA-216", "reviewer")
	withLegionAgent(t, rig.deps, stopped)
	rig.register(t, agent, nil)
	rig.stop(t, agent)
	rig.record(t, agent)

	bySession := rig.send(t, agent, nil)
	byRole := sendMarkedByDispatch(t, rig.mux, principal, agent, stopped.RoleToken, "what did the review find?")
	for _, answer := range []struct {
		path                                  string
		status                                int
		raw, recipient, recipientState, state string
	}{
		{"a send to the stopped agent's session", bySession.status, bySession.raw, bySession.Recipient, bySession.RecipientState, bySession.State},
		{"a send marked with the stopped agent's role", byRole.status, byRole.raw, byRole.Recipient, byRole.RecipientState, byRole.State},
	} {
		if answer.status != http.StatusOK || answer.recipient != agent || answer.recipientState != string(session.Gone) || answer.state != "" {
			t.Errorf("%s: status %d, body %s; want 200 handed off to %s with recipient_state gone and no state",
				answer.path, answer.status, answer.raw, agent)
		}
	}
	if count, _ := handoffs(t, rig.harness.client, agent); count != 2 {
		t.Fatalf("the stream holds %d hand-offs for %s, want one for each send", count, agent)
	}
}
