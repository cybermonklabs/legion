package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/listenerwire"
)

// writeLegionAgent answers GET /v1/legion/agents/sessions/<sessionID> as the listener does
// (cmd/listener/legion_agents.go, legionAgentSessionHandler): the registry's entry for a session
// whose role token is roleToken, 404 "unknown legion agent <id>" for a session it names no entry
// of, and 503 while fail is set, as a registry that did not answer.
func writeLegionAgent(w http.ResponseWriter, sessionID, roleToken string, fail bool) {
	switch {
	case fail:
		WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "envoy: the legion agent registry did not answer: test"})
	case roleToken == "":
		WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Error: listenerwire.UnknownLegionAgentError(sessionID)})
	default:
		role, _ := cutLegionRole(roleToken)
		WriteJSON(w, http.StatusOK, listenerwire.LegionAgentAnswer{LegionAgent: listenerwire.LegionAgent{
			LegionAgentEntry: listenerwire.LegionAgentEntry{
				SessionID: sessionID, LegionProject: role.project, Issue: role.issue, Role: role.role,
				RoleToken: roleToken, Title: "a stopped agent", Harness: "omp",
			},
		}})
	}
}

// stoppedPrivateAgents is a listener that knows three stopped sessions by their known-session
// records alone, whose records name no roles: priv-old-session, the reviewer of PRIV-1 that a
// relaunch replaced, and priv-done-session, the implementer of PRIV-2, an issue that has left the
// daemon's state, each of which the Legion agent registry names; and other-stopped-session, which
// the registry names no entry of.
func stoppedPrivateAgents(t *testing.T) *queueingListener {
	t.Helper()
	capabilities := []string{"aside", "btw", "steer"}
	return newQueueingListener(t, map[string]fakeSession{
		"priv-old-session":      {title: "reviewer of PRIV-1", capabilities: capabilities, stopped: true, agentRole: "legion-priv-priv-1-reviewer"},
		"priv-done-session":     {title: "implementer of PRIV-2", capabilities: capabilities, stopped: true, agentRole: "legion-priv-priv-2-implementer"},
		"other-stopped-session": {title: "a stopped session", capabilities: capabilities, stopped: true},
	})
}

// sendsTo is how many sends the listener stored for session (sentTo).
func (l *queueingListener) sendsTo(session string) int { return len(l.sentTo(session)) }

// A session is the agent the listener's Legion agent registry names it, running or stopped, and is
// held to the rule that agent's role is held to: a restricted member reaches a stopped agent of a
// private project she does not see by no message to its session id, whether the daemon relaunched
// that agent's claim in another session or its issue has left the daemon's state. The registry is
// the one source that outlives the session. Carol,
// restricted and listed on TEST alone, messages priv-old-session and priv-done-session, the stopped
// PRIV agents. Each attempt fails with the text of a session the listener holds no record of,
// names no session, and nothing is sent or stored. The controls, sent first: bob's message to
// priv-old-session is stored for it, and carol's message to other-stopped-session, which the
// registry names no entry of, is stored too.
func TestARestrictedMembersMessageToAStoppedAgentOfAPrivateProjectReachesNothing(t *testing.T) {
	t.Parallel()
	listener := stoppedPrivateAgents(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	message := func(writer, session string) model.MessageDelivery {
		t.Helper()
		sent := createIssueMessage(t, handler, "TEST-1", map[string]any{
			"body": "Read this.", "target": "session:" + session, "delivery": "aside",
		}, writer)
		if len(sent.Deliveries) != 1 {
			t.Fatalf("%s's message to session:%s has attempts %#v, want one", writer, session, sent.Deliveries)
		}
		return sent.Deliveries[0]
	}

	if bobs := message("bob", "priv-old-session"); bobs.State == model.DeliveryStateFailed {
		t.Fatalf("bob's message to the stopped session:priv-old-session failed (%q), want it stored for the session", deref(bobs.Error))
	}
	if other := message(restrictedCarol, "other-stopped-session"); other.State == model.DeliveryStateFailed {
		t.Fatalf("carol's message to the stopped session:other-stopped-session failed (%q), want it stored for the session", deref(other.Error))
	}
	for _, session := range []string{"priv-old-session", "priv-done-session"} {
		refused := contracts.NoLiveSession + " " + session
		carols := message(restrictedCarol, session)
		if carols.State != model.DeliveryStateFailed || carols.SessionID != "" || deref(carols.Error) != refused || carols.EnvelopeID != nil {
			t.Errorf("carol's message to session:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session",
				session, carols.State, carols.SessionID, deref(carols.Error), deref(carols.EnvelopeID), refused)
		}
	}
	if old, done := listener.sendsTo("priv-old-session"), listener.sendsTo("priv-done-session"); old != 1 || done != 0 {
		t.Errorf("the listener took %d sends for priv-old-session and %d for priv-done-session, want bob's one and none", old, done)
	}
}

// A project's controller is held as its other agents are once it has stopped: the Legion agent
// registry names priv-controller-session PRIV's controller (legion-priv-controller), as the daemon
// writes its controller's registration, and PRIV's daemon reports the token priv, so the role is
// PRIV's (legion.ControllerProject). Carol, restricted and listed on TEST alone, messages that
// stopped session: the attempt fails with the text of a session the listener holds no record of,
// names no session, and nothing is sent or stored. The control, sent first: bob's same message is
// stored for the session.
func TestARestrictedMembersMessageToAStoppedControllerOfAPrivateProjectReachesNothing(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, map[string]fakeSession{
		"priv-controller-session": {title: "PRIV's controller", capabilities: []string{"aside", "btw", "steer"}, stopped: true, agentRole: "legion-priv-controller"},
	})
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	newFakeLegionDaemon(t, handler, privateTestProject).read(t, database, legionStateReporting(privateTestProject, "priv", ""))
	message := func(writer string) model.MessageDelivery {
		t.Helper()
		sent := createIssueMessage(t, handler, "TEST-1", map[string]any{
			"body": "Read this.", "target": "session:priv-controller-session", "delivery": "aside",
		}, writer)
		if len(sent.Deliveries) != 1 {
			t.Fatalf("%s's message to session:priv-controller-session has attempts %#v, want one", writer, sent.Deliveries)
		}
		return sent.Deliveries[0]
	}

	if bobs := message("bob"); bobs.State == model.DeliveryStateFailed {
		t.Fatalf("bob's message to the stopped session:priv-controller-session failed (%q), want it stored for the session", deref(bobs.Error))
	}
	refused := contracts.NoLiveSession + " priv-controller-session"
	if carols := message(restrictedCarol); carols.State != model.DeliveryStateFailed || carols.SessionID != "" || deref(carols.Error) != refused || carols.EnvelopeID != nil {
		t.Errorf("carol's message to session:priv-controller-session is %s (session %q, error %q, envelope %q), want it failed %q with no session",
			carols.State, carols.SessionID, deref(carols.Error), deref(carols.EnvelopeID), refused)
	}
	if sent := listener.sendsTo("priv-controller-session"); sent != 1 {
		t.Errorf("the listener took %d sends for priv-controller-session, want bob's one", sent)
	}
}

// A read of the Legion agent registry that fails reaches nothing for a writer who does not see
// every project: a send to a stopped session by its id is refused when the registry does not answer
// whose agent the session is, rather than let through to what may be a private project's agent - a
// 503, and the router's own 404 of a listener without the route, which says nothing of the
// session. Only the registry's `unknown legion agent` 404 says the session is no agent. The refusal
// is the listener's outage, never "no live session": the session may well exist. Bob, a full
// member who sees every project Dispatch holds, reaches a Legion role of any of them, so no answer
// of the registry could refuse him, and his same message is stored during either failure. The
// control, sent first, is carol's same message while the registry answers that it names no entry
// of the session, which is stored.
func TestARestrictedMembersMessageToAStoppedSessionIsRefusedWhileTheAgentRegistryDoesNotAnswer(t *testing.T) {
	t.Parallel()
	listener := stoppedPrivateAgents(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	message := func(writer string) model.MessageDelivery {
		t.Helper()
		sent := createIssueMessage(t, handler, "TEST-1", map[string]any{
			"body": "Read this.", "target": "session:other-stopped-session", "delivery": "aside",
		}, writer)
		return sent.Deliveries[0]
	}

	if stored := message(restrictedCarol); stored.State == model.DeliveryStateFailed {
		t.Fatalf("carol's message to session:other-stopped-session failed (%q) while the registry answers, want it stored", deref(stored.Error))
	}
	for name, fail := range map[string]*atomic.Bool{"a 503": &listener.agentsFail, "a router 404": &listener.agentsRouteMissing} {
		fail.Store(true)
		carols := message(restrictedCarol)
		outage := strings.HasPrefix(deref(carols.Error), listenerUnreachablePrefix) || strings.HasPrefix(deref(carols.Error), listenerAnsweredPrefix)
		if carols.State != model.DeliveryStateFailed || carols.SessionID != "" || carols.EnvelopeID != nil || !outage {
			t.Errorf("carol's message to session:other-stopped-session is %s (session %q, error %q, envelope %q) while the registry answers %s, want it failed with the listener's outage and no session",
				carols.State, carols.SessionID, deref(carols.Error), deref(carols.EnvelopeID), name)
		}
		if bobs := message("bob"); bobs.State == model.DeliveryStateFailed {
			t.Errorf("bob's message to session:other-stopped-session failed (%q) while the registry answers %s, want it stored", deref(bobs.Error), name)
		}
		fail.Store(false)
	}
	if sent := listener.sendsTo("other-stopped-session"); sent != 3 {
		t.Errorf("the listener took %d sends for other-stopped-session, want the control's and bob's two", sent)
	}
}

// An issue's route to a session is answered 503 ENVOY_UNAVAILABLE, not refused as an invalid route,
// while the Legion agent registry does not answer whose agent the session is, for a writer who does
// not see every project: the route is not taken, and the writer is told the listener did not
// answer. Bob, who sees every project, routes the issue to it all the same. The control, first, is
// carol's route while the registry answers that it names no entry of the session, which is taken.
func TestARestrictedMembersRouteToASessionIsUnavailableWhileTheAgentRegistryDoesNotAnswer(t *testing.T) {
	t.Parallel()
	listener := stoppedPrivateAgents(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	route := map[string]any{"route": "session:other-stopped-session"}
	none := map[string]any{"route": ""}

	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", route, restrictedCarol); patched.Code != http.StatusOK {
		t.Fatalf("carol's route write to session:other-stopped-session while the registry answers: status=%d body=%s, want 200", patched.Code, patched.Body.String())
	}
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", none, "bob"); patched.Code != http.StatusOK {
		t.Fatalf("bob clears TEST-1's route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	listener.agentsFail.Store(true)
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", route, restrictedCarol)
	if patched.Code != http.StatusServiceUnavailable || !strings.Contains(patched.Body.String(), "ENVOY_UNAVAILABLE") {
		t.Errorf("carol's route write to session:other-stopped-session while the registry answers 503: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", patched.Code, patched.Body.String())
	}
	if got := issueRoute(t, handler, "TEST-1"); got != nil {
		t.Errorf("after carol's route write TEST-1's route is %q, want none", *got)
	}
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", route, "bob"); patched.Code != http.StatusOK {
		t.Errorf("bob's route write to session:other-stopped-session while the registry answers 503: status=%d body=%s, want 200", patched.Code, patched.Body.String())
	}
}

// An issue's route to a stopped agent of a private project is refused to a writer who does not
// see the project, as a route to that agent's role is, the issue being the post: the outbox would
// send every notify event of TEST-1 to that agent. The control, after carol's refused write, is
// bob's same write, which is taken.
func TestARestrictedMembersRouteToAStoppedAgentOfAPrivateProjectIsRefused(t *testing.T) {
	t.Parallel()
	listener := stoppedPrivateAgents(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	route := map[string]any{"route": "session:priv-old-session"}

	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", route, restrictedCarol); patched.Code != http.StatusBadRequest {
		t.Errorf("carol's route write to session:priv-old-session: status=%d body=%s, want 400 ROUTE_INVALID", patched.Code, patched.Body.String())
	}
	if got := issueRoute(t, handler, "TEST-1"); got != nil {
		t.Errorf("after carol's route write TEST-1's route is %q, want none", *got)
	}
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", route, "bob"); patched.Code != http.StatusOK {
		t.Fatalf("bob's route write to session:priv-old-session: status=%d body=%s, want 200", patched.Code, patched.Body.String())
	}
}

// An ask's answer names a stopped agent of a private project its answerer does not see in no
// named_targets: carol's answer on TEST-1 names priv-old-session and other-stopped-session, and
// records the second alone, the control, which the registry names no entry of.
func TestAnAnswerNamesNoStoppedAgentOfAProjectItsAnswererMayNotReach(t *testing.T) {
	t.Parallel()
	listener := stoppedPrivateAgents(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	ask := createChangeableAsk(t, handler, "TEST-1")
	text := "Ship it, say [@Old](dispatch://agent/priv-old-session) and [@Other](dispatch://agent/other-stopped-session)."
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": text, "expected_answer_at": nil,
	}, restrictedCarol); answered.Code != http.StatusOK {
		t.Fatalf("carol's answer: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	recorded := answeredParties(t, database, ask.ID)
	if want := []string{"session:other-stopped-session"}; len(recorded) != 1 || !slices.Equal(recorded[0].targets, want) {
		t.Errorf("carol's answer records named_targets %+v, want %v: no stopped PRIV agent", recorded, want)
	}
}

// A broadcast names a stopped agent of a private project its sender does not see by nothing of its
// own: carol's broadcast to priv-old-session, PRIV-1's reviewer by the Legion agent registry, and
// to other-stopped-session leaves priv-old-session out as a session the listener holds no record
// of, with no title and nothing stored for it, where its own record's title and the mode it does
// not advertise would name a private issue. The control, sent first, is bob's same broadcast, which
// leaves it out for the mode it does not advertise, by its title.
func TestARestrictedMembersBroadcastNamesNoStoppedAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, map[string]fakeSession{
		"priv-old-session":      {title: "reviewer of PRIV-1", capabilities: []string{"btw"}, stopped: true, agentRole: "legion-priv-priv-1-reviewer"},
		"other-stopped-session": {title: "a stopped session", capabilities: []string{"aside", "btw", "steer"}, stopped: true},
	})
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	broadcast := func(sender string) (broadcastCreated, string) {
		t.Helper()
		sent := postBroadcast(t, handler, map[string]any{
			"body": "Read this.", "delivery": "aside", "session_ids": []string{"priv-old-session", "other-stopped-session"},
		}, sender)
		if sent.Code != http.StatusCreated {
			t.Fatalf("%s's broadcast: status=%d body=%s, want 201", sender, sent.Code, sent.Body.String())
		}
		body := sent.Body.String()
		return decodeBody[broadcastCreated](t, sent), body
	}
	recipients := func(created broadcastCreated) []string {
		var ids []string
		for _, recipient := range created.Recipients {
			ids = append(ids, recipient.SessionID)
		}
		return ids
	}

	bobs, _ := broadcast("bob")
	if want := []broadcastExclusion{{SessionID: "priv-old-session", Title: "reviewer of PRIV-1", Reason: "does not advertise aside"}}; !slices.Equal(bobs.Excluded, want) || !slices.Equal(recipients(bobs), []string{"other-stopped-session"}) {
		t.Fatalf("bob's broadcast sent to %v and left out %+v, want other-stopped-session and %+v", recipients(bobs), bobs.Excluded, want)
	}
	carols, body := broadcast(restrictedCarol)
	if want := []broadcastExclusion{{SessionID: "priv-old-session", Reason: contracts.NoLiveSession}}; !slices.Equal(carols.Excluded, want) || !slices.Equal(recipients(carols), []string{"other-stopped-session"}) {
		t.Errorf("carol's broadcast sent to %v and left out %+v, want other-stopped-session and %+v", recipients(carols), carols.Excluded, want)
	}
	if strings.Contains(body, "PRIV-1") {
		t.Errorf("carol's broadcast answers %s, which names PRIV-1", body)
	}
}

// An issue's subscriber list leaves out a stopped agent of a project the caller does not see: the
// listener's sessions list names no stopped session, so the Legion agent registry alone tells
// whose agent it is. priv-old-session, which the registry names PRIV-1's reviewer, and
// other-stopped-session, which it names no entry of, both follow TEST-1. Bob's read, the control,
// lists both; carol, restricted and listed on TEST alone, reads other-stopped-session alone. While
// the registry read of other-stopped-session answers 503, carol's list leaves it out too, and bob,
// who sees every project Dispatch holds and so could be hidden nothing, still lists both; once the
// registry answers again, carol reads it again.
func TestARestrictedMembersSubscriberListLeavesOutAStoppedAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	setup := newQueueingListener(t, nil)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: setup.url})
	seedRestrictedCarol(t, handler, database, deps)
	topics := []string{"notifications.dispatch.issue.TEST-1.>"}
	url, fake := newFakeListener(t, map[string][]string{"priv-old-session": topics, "other-stopped-session": topics}, []map[string]any{})
	fake.agents = map[string]string{"priv-old-session": "legion-priv-priv-1-reviewer"}
	handler = newSubscribersHandler(t, database, url)
	subscribers := func(reader string) []string {
		t.Helper()
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil, reader)
		if read.Code != http.StatusOK {
			t.Fatalf("%s reads TEST-1's subscribers: status=%d body=%s", reader, read.Code, read.Body.String())
		}
		var ids []string
		for _, row := range decodeBody[[]subscriber](t, read) {
			ids = append(ids, row.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	if got, want := subscribers("bob"), []string{"other-stopped-session", "priv-old-session"}; !slices.Equal(got, want) {
		t.Fatalf("bob reads TEST-1's subscribers as %v, want %v", got, want)
	}
	if got := subscribers(restrictedCarol); !slices.Equal(got, []string{"other-stopped-session"}) {
		t.Errorf("carol reads TEST-1's subscribers as %v, want other-stopped-session alone", got)
	}
	fake.mu.Lock()
	fake.agentsFail = map[string]bool{"other-stopped-session": true}
	fake.mu.Unlock()
	if got := subscribers(restrictedCarol); len(got) != 0 {
		t.Errorf("while the registry read of other-stopped-session fails, carol reads TEST-1's subscribers as %v, want none", got)
	}
	if got, want := subscribers("bob"), []string{"other-stopped-session", "priv-old-session"}; !slices.Equal(got, want) {
		t.Errorf("while the registry read of other-stopped-session fails, bob reads TEST-1's subscribers as %v, want %v", got, want)
	}
	fake.mu.Lock()
	fake.agentsFail = nil
	fake.mu.Unlock()
	if got := subscribers(restrictedCarol); !slices.Equal(got, []string{"other-stopped-session"}) {
		t.Errorf("once the registry answers again, carol reads TEST-1's subscribers as %v, want other-stopped-session alone", got)
	}
}

// A session whose id the Legion agent registry can hold no entry of is a session the registry
// cannot clear, not one it clears: the listener registers a session under any id of nats.go's key
// alphabet, '=' among them, and lets it claim a Legion role, while the registry keys only
// [A-Za-z0-9_-]. priv=held, such a session, stopped after it held PRIV-1's reviewer, follows
// TEST-1 beside other-stopped-session, which the registry names no entry of. Carol, restricted and
// listed on TEST alone, does not read priv=held among TEST-1's subscribers, with the registry up
// and while it answers 503. The controls: with the registry up, carol reads other-stopped-session,
// and bob, who sees every project, reads both. (No send reaches such a session by its id: a
// session route's grammar is the registry's, model.ParseRoute.)
func TestARestrictedMembersSubscriberListClearsNoSessionTheRegistryCanHoldNoEntryOf(t *testing.T) {
	t.Parallel()
	setup := newQueueingListener(t, nil)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: setup.url})
	seedRestrictedCarol(t, handler, database, deps)
	topics := []string{"notifications.dispatch.issue.TEST-1.>"}
	url, fake := newFakeListener(t, map[string][]string{"priv=held": topics, "other-stopped-session": topics}, []map[string]any{})
	subscribersHandler := newSubscribersHandler(t, database, url)
	subscribers := func(reader string) []string {
		t.Helper()
		read := dispatchRequest(t, subscribersHandler, http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil, reader)
		if read.Code != http.StatusOK {
			t.Fatalf("%s reads TEST-1's subscribers: status=%d body=%s", reader, read.Code, read.Body.String())
		}
		var ids []string
		for _, row := range decodeBody[[]subscriber](t, read) {
			ids = append(ids, row.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	if got, want := subscribers("bob"), []string{"other-stopped-session", "priv=held"}; !slices.Equal(got, want) {
		t.Fatalf("bob reads TEST-1's subscribers as %v, want %v", got, want)
	}
	for _, outage := range []bool{false, true} {
		fake.mu.Lock()
		fake.agentsFail = nil
		if outage {
			fake.agentsFail = map[string]bool{"priv=held": true, "other-stopped-session": true}
		}
		fake.mu.Unlock()
		want := []string{"other-stopped-session"}
		if outage {
			want = nil
		}
		if got := subscribers(restrictedCarol); !slices.Equal(got, want) {
			t.Errorf("carol reads TEST-1's subscribers as %v (registry failing %v), want %v", got, outage, want)
		}
	}
}

// A write's audience (write_recipients) names a subscriber its writer may not read of no more than
// the subscriber list does: priv-old-session, which the Legion agent registry names PRIV-1's
// reviewer; priv-controller-session, a live session whose record holds PRIV's controller role, which
// the registry holds no entry of; and other-stopped-session, which it names no entry of, all follow
// TEST-1. Bob's comment on TEST-1, the control, names all three as subscribed; carol's, restricted
// and listed on TEST alone, names other-stopped-session alone. While the registry read of
// other-stopped-session answers 503, carol's comment answers an audience that is not known, since
// a subscriber it left out may be no agent at all; bob, who sees every project Dispatch holds,
// still reads a known audience of all three.
func TestARestrictedMembersWriteAudienceLeavesOutAStoppedAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	topics := []string{"notifications.dispatch.issue.TEST-1.>"}
	controller := fakeSession{title: "PRIV's controller", capabilities: []string{"aside", "btw", "steer"}, roles: []string{"legion-priv-controller"}}
	url, fake := newFakeListener(t,
		map[string][]string{"priv-old-session": topics, "other-stopped-session": topics, "priv-controller-session": topics},
		[]map[string]any{liveRow("priv-controller-session", controller)})
	fake.agents = map[string]string{"priv-old-session": "legion-priv-priv-1-reviewer"}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: url})
	served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: database}, ids)
	}
	seedRestrictedCarol(t, handler, database, deps)
	newFakeLegionDaemon(t, handler, privateTestProject).read(t, database, legionStateReporting(privateTestProject, "priv", ""))
	audience := func(writer string) (subscribed []string, known bool) {
		t.Helper()
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/TEST-1/comments", map[string]any{"body": "Who reads this?"}, writer)
		if written.Code != http.StatusCreated {
			t.Fatalf("%s's comment on TEST-1: status=%d body=%s", writer, written.Code, written.Body.String())
		}
		answer := decodeBody[struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}](t, written)
		if answer.Recipients == nil {
			t.Fatalf("%s's comment on TEST-1 answers no audience", writer)
		}
		for _, item := range answer.Recipients.Items {
			if item.Kind == "session" && item.State == "subscribed" {
				subscribed = append(subscribed, item.ID)
			}
		}
		slices.Sort(subscribed)
		return subscribed, answer.Recipients.Known
	}
	all := []string{"other-stopped-session", "priv-controller-session", "priv-old-session"}
	if got, known := audience("bob"); !known || !slices.Equal(got, all) {
		t.Fatalf("bob's comment names the subscribers %v (known %v), want %v, known", got, known, all)
	}
	if got, known := audience(restrictedCarol); !known || !slices.Equal(got, []string{"other-stopped-session"}) {
		t.Errorf("carol's comment names the subscribers %v (known %v), want other-stopped-session alone, known", got, known)
	}
	fake.mu.Lock()
	fake.agentsFail = map[string]bool{"other-stopped-session": true}
	fake.mu.Unlock()
	if got, known := audience(restrictedCarol); known || len(got) != 0 {
		t.Errorf("while the registry read of other-stopped-session fails, carol's comment names the subscribers %v (known %v), want none, not known", got, known)
	}
	if got, known := audience("bob"); !known || !slices.Equal(got, all) {
		t.Errorf("while the registry read of other-stopped-session fails, bob's comment names the subscribers %v (known %v), want %v, known", got, known, all)
	}
}

// A write's audience names a session it reaches by the issue's route or as an ask's follower, not
// only a subscriber, by the same rule: bob, who sees PRIV, routes TEST-1 to priv-old-session, which
// the Legion agent registry names PRIV-1's reviewer, and puts it on a TEST-1 ask's followers. His
// comment and his answer name it as routed, the control; carol's comment and answer name it in no
// item.
func TestARestrictedMembersWriteAudienceLeavesOutARoutedStoppedAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	url, fake := newFakeListener(t, map[string][]string{}, []map[string]any{})
	fake.agents = map[string]string{"priv-old-session": "legion-priv-priv-1-reviewer"}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: url})
	served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: database}, ids)
	}
	seedRestrictedCarol(t, handler, database, deps)
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", map[string]any{"route": "session:priv-old-session"}, "bob"); patched.Code != http.StatusOK {
		t.Fatalf("bob routes TEST-1 to session:priv-old-session: status=%d body=%s", patched.Code, patched.Body.String())
	}
	names := func(what, writer string, written *httptest.ResponseRecorder) []string {
		t.Helper()
		answer := decodeBody[struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}](t, written)
		if answer.Recipients == nil {
			t.Fatalf("%s's %s answers no audience", writer, what)
		}
		var named []string
		for _, item := range answer.Recipients.Items {
			if item.Kind == "session" && item.ID == "priv-old-session" {
				named = append(named, item.State)
			}
		}
		return named
	}
	comment := func(writer string) []string {
		t.Helper()
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/TEST-1/comments", map[string]any{"body": "Who reads this?"}, writer)
		if written.Code != http.StatusCreated {
			t.Fatalf("%s's comment on TEST-1: status=%d body=%s", writer, written.Code, written.Body.String())
		}
		return names("comment", writer, written)
	}
	if got := comment("bob"); !slices.Contains(got, "routed") {
		t.Fatalf("bob's comment names priv-old-session as %v, want routed", got)
	}
	if got := comment(restrictedCarol); len(got) != 0 {
		t.Errorf("carol's comment names priv-old-session as %v, want it in no item", got)
	}

	// Each answer closes its ask, so each writer answers an ask of its own, which bob made
	// priv-old-session a follower of.
	answer := func(writer string) []string {
		t.Helper()
		ask := createChangeableAsk(t, handler, "TEST-1")
		if followed := dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/priv-old-session", nil, "bob"); followed.Code != http.StatusNoContent {
			t.Fatalf("bob puts priv-old-session on the ask's followers: status=%d body=%s", followed.Code, followed.Body.String())
		}
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
			"selected": []string{"Ship"}, "text": "My answer.", "expected_answer_at": nil,
		}, writer)
		if written.Code != http.StatusOK {
			t.Fatalf("%s's answer: status=%d body=%s", writer, written.Code, written.Body.String())
		}
		return names("answer", writer, written)
	}
	if got := answer("bob"); !slices.Contains(got, "routed") {
		t.Fatalf("bob's answer names priv-old-session as %v, want routed", got)
	}
	if got := answer(restrictedCarol); len(got) != 0 {
		t.Errorf("carol's answer names priv-old-session as %v, want it in no item", got)
	}
}
