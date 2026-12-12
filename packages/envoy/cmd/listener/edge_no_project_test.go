package main

// edge_no_project_test.go holds the edge to a session's own agent subject in the new form under no
// project (contracts.AgentSubject(contracts.NoProject, session)): the session follows it and
// receives what is stored on it whatever projects its token lists, and no session follows or
// receives another session's (ownAgentSubject, ownFrameAgentSubject, roleMarkOnAgentSubject). The
// rows run on the edge rig (edge_rig_test.go), so their control is every edge row's: with
// ENVOY_EDGE_PROJECTS set empty the listener is in no edge mode, and each row fails naming the call
// it expected refused or the frame it expected withheld.

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// A registration at the edge follows the session's own agent subject under no project under a
// named token of the private project PRIV, a person token of PRIV and one of PRIV and SECOND, and
// is refused 403 token_not_admitted under a token listing no project, as every call is
// (EdgeAdmits). Under no project it refuses 403 topic_not_in_project another session's agent
// subject and each wildcard where the session would be.
func TestAnEdgeFollowsTheSessionsOwnAgentSubjectUnderNoProject(t *testing.T) {
	t.Parallel()
	projects := edgeTestProjects(t)
	if len(projects) > 0 {
		projects = []string{"PRIV", "SECOND"}
	}
	rig := newEdgeRigServing(t, projects)
	const sessionID, other = "ses_edge_no_project", "ses_edge_no_project_other"
	own := contracts.AgentSubject(contracts.NoProject, sessionID)
	// Each token is one of its own: the verifier keeps a live answer for a while, so one token
	// cannot be made to list other projects between two calls.
	token := func(name, scope string, projects ...string) string {
		answer := sessionAnswer(sessionID, "outside@example.com", rig.caller.JKT())
		answer.ProjectScope, answer.Projects = scope, projects
		rig.broker.Says(name, answer)
		return name
	}
	priv := token("token-of-priv", ciphertoken.ProjectScopePerson, "PRIV")

	requireEdgeRefusal(t, rig.subscribe(t, token("token-of-no-project", ciphertoken.ProjectScopePerson), sessionID, own),
		http.StatusForbidden, "token_not_admitted", "the registration of "+own+" under a token listing no project")
	for _, tc := range []struct{ name, token string }{
		{"a named token of the private project PRIV", token("named-token-of-priv", ciphertoken.ProjectScopeNamed, "PRIV")},
		{"a person token of PRIV", priv},
		{"a person token of PRIV and SECOND", token("token-of-priv-and-second", ciphertoken.ProjectScopePerson, "PRIV", "SECOND")},
	} {
		requireStatus(t, rig.subscribe(t, tc.token, sessionID, own), http.StatusOK, "the registration of "+own+" under "+tc.name)
	}
	refused := []string{
		contracts.AgentSubject(contracts.NoProject, other),
		contracts.AgentSubject(contracts.NoProject, "*"),
		contracts.AgentSubject(contracts.NoProject, ">"),
	}
	requireTopicRefusal(t, rig.subscribe(t, priv, sessionID, refused...), "topic_not_in_project", refused...)
}

// The edge hands a message stored on a session's own agent subject under no project to the session
// in two contexts at once, each holding it to a token of its own: the relay to the token the
// session's registration was admitted on (PRIV), and the relay socket to the token it was opened
// with (PRIV and SECOND). A role-marked send stored there reaches the session too, under the same
// topic or under a previous holder's agent subject under no project, the topic a kept or taken
// copy keeps. Another session's agent subject under no project, added to the session's consumer
// as a listener-grant user can, is withheld from the session and counted, while that other session
// receives its own message. The relay sends in stream order, so a session's next frame being a
// marker stored after a message shows the message never reached it.
func TestAnEdgeRelaysTheSessionsOwnAgentSubjectUnderNoProjectToItAlone(t *testing.T) {
	t.Parallel()
	projects := edgeTestProjects(t)
	if len(projects) > 0 {
		projects = []string{"PRIV", "SECOND"}
	}
	rig := newEdgeRigRelayingToSockets(t, projects)
	const sessionID, other, previous = "ses_edge_no_project_relay", "ses_edge_no_project_relay_other", "ses_edge_no_project_previous"
	own := contracts.AgentSubject(contracts.NoProject, sessionID)
	others := contracts.AgentSubject(contracts.NoProject, other)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	otherStandIn := startSessionStandIn(t, rig.url, other, answerDone)
	var socket *relaySocketClient
	// A listener in no edge mode serves no relay socket (relaySocketRoute).
	if rig.edgeOn() {
		replica := newRelaySocketReplica(t, rig.url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
		token := "socket-token-of-" + sessionID
		replica.broker.Says(token, relaySocketAnswer(sessionID, replica.caller.JKT(), time.Hour, "PRIV", "SECOND"))
		socket = replica.openWith(t, sessionID, token)
		socket.subscribeOwn(sessionID)
	}
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID, own), http.StatusOK, "the registration of "+own)
	requireStatus(t, rig.subscribe(t, rig.personToken(other, "PRIV"), other), http.StatusOK, "the registration of "+other)

	// The relay restarts the session's consumer on its stored filter when its run starts, so the
	// filter is changed only after a frame of that run.
	first, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	standIn.noneBefore(t, first)
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	js := rig.harness.client.JS()
	info, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read %s's consumer %s: %v", sessionID, name, err)
	}
	config := info.Config
	if config.FilterSubject != "" {
		config.FilterSubjects = []string{config.FilterSubject}
		config.FilterSubject = ""
	}
	config.FilterSubjects = append(config.FilterSubjects, others)
	if _, err := js.UpdateConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("add %s to %s's consumer: %v", others, sessionID, err)
	}

	storeRoleMarked := func(topic string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(topic, "edge-no-project-role-"+id.New())
		item.Role = "legion-priv-priv-1-tester"
		if _, err := js.Publish(own, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store a role-marked frame on %s: %v", own, err)
		}
		return item
	}
	direct, _ := rig.storeEvent(t, own)
	roleMarked := storeRoleMarked(own)
	copied := storeRoleMarked(contracts.AgentSubject(contracts.NoProject, previous))
	othersMessage, _ := rig.storeEvent(t, others)
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))

	delivered := []contracts.Envelope{direct, roleMarked, copied, marker}
	for _, want := range delivered {
		standIn.noneBefore(t, want)
	}
	otherStandIn.noneBefore(t, othersMessage)
	if socket == nil {
		return
	}
	for _, want := range append([]contracts.Envelope{first}, delivered...) {
		frame := socket.next(listenerWaitBound(t))
		var item contracts.Envelope
		if frame.Op != "msg" || json.Unmarshal(frame.data(t), &item) != nil || item.EventID != want.EventID {
			t.Fatalf("the relay socket sent %s, want the msg frame of %s on %s", frame.raw, want.EventID, want.Topic)
		}
	}
	if withheld := rig.withheld(t, withheldProjectNotHeld); withheld != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason=%q} = %d, want 1: the message on %s`, withheldProjectNotHeld, withheld, others)
	}
}
