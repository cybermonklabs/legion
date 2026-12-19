package api

import (
	"context"
	"net/http"
	"slices"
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
		WriteJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "unknown legion agent " + sessionID})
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
// the registry names no entry of. No whole read of PRIV's daemon names any of them.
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
// the one source that outlives the session, and no whole read of the daemon is made here. Carol,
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

// A read of the Legion agent registry that fails reaches nothing: a send to a stopped session by
// its id is refused when the registry does not answer whose agent the session is, rather than let
// through to what may be a private project's agent - a 503, and the router's own 404 of a
// listener without the route, which says nothing of the session. Only the registry's `unknown
// legion agent` 404 says the session is no agent. The control, sent first, is carol's same message
// while the registry answers that it names no entry of the session, which is stored.
func TestARestrictedMembersMessageToAStoppedSessionIsRefusedWhileTheAgentRegistryDoesNotAnswer(t *testing.T) {
	t.Parallel()
	listener := stoppedPrivateAgents(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	message := func() model.MessageDelivery {
		t.Helper()
		sent := createIssueMessage(t, handler, "TEST-1", map[string]any{
			"body": "Read this.", "target": "session:other-stopped-session", "delivery": "aside",
		}, restrictedCarol)
		return sent.Deliveries[0]
	}

	if stored := message(); stored.State == model.DeliveryStateFailed {
		t.Fatalf("carol's message to session:other-stopped-session failed (%q) while the registry answers, want it stored", deref(stored.Error))
	}
	refused := contracts.NoLiveSession + " other-stopped-session"
	for name, fail := range map[string]*atomic.Bool{"a 503": &listener.agentsFail, "a router 404": &listener.agentsRouteMissing} {
		fail.Store(true)
		if carols := message(); carols.State != model.DeliveryStateFailed || carols.SessionID != "" || deref(carols.Error) != refused {
			t.Errorf("carol's message to session:other-stopped-session is %s (session %q, error %q) while the registry answers %s, want it failed %q",
				carols.State, carols.SessionID, deref(carols.Error), name, refused)
		}
		fail.Store(false)
	}
	if sent := listener.sendsTo("other-stopped-session"); sent != 1 {
		t.Errorf("the listener took %d sends for other-stopped-session, want the control's one", sent)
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

// An issue's subscriber list leaves out a stopped agent of a project the caller does not see: the
// listener's sessions list names no stopped session, so the Legion agent registry alone tells
// whose agent it is. priv-old-session, which the registry names PRIV-1's reviewer, and
// other-stopped-session, which it names no entry of, both follow TEST-1. Bob's read, the control,
// lists both; carol, restricted and listed on TEST alone, reads other-stopped-session alone.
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
}

// A write's audience (write_recipients) names a subscriber its writer may not read of no more than
// the subscriber list does: priv-old-session, which the Legion agent registry names PRIV-1's
// reviewer; priv-controller-session, a live session whose record holds PRIV's controller role, which
// the registry holds no entry of; and other-stopped-session, which it names no entry of, all follow
// TEST-1. Bob's comment on TEST-1, the control, names all three as subscribed; carol's, restricted
// and listed on TEST alone, names other-stopped-session alone.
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
	audience := func(writer string) []string {
		t.Helper()
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/TEST-1/comments", map[string]any{"body": "Who reads this?"}, writer)
		if written.Code != http.StatusCreated {
			t.Fatalf("%s's comment on TEST-1: status=%d body=%s", writer, written.Code, written.Body.String())
		}
		answer := decodeBody[struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}](t, written)
		if answer.Recipients == nil || !answer.Recipients.Known {
			t.Fatalf("%s's comment on TEST-1 answers the audience %+v, want a known one", writer, answer.Recipients)
		}
		var subscribed []string
		for _, item := range answer.Recipients.Items {
			if item.Kind == "session" && item.State == "subscribed" {
				subscribed = append(subscribed, item.ID)
			}
		}
		slices.Sort(subscribed)
		return subscribed
	}
	if got, want := audience("bob"), []string{"other-stopped-session", "priv-controller-session", "priv-old-session"}; !slices.Equal(got, want) {
		t.Fatalf("bob's comment names the subscribers %v, want %v", got, want)
	}
	if got := audience(restrictedCarol); !slices.Equal(got, []string{"other-stopped-session"}) {
		t.Errorf("carol's comment names the subscribers %v, want other-stopped-session alone", got)
	}
}
