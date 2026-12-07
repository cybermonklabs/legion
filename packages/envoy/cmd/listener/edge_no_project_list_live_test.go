//go:build natslive

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeNoProjectListEdgeStartsWithNoProjectSetting holds the first clause of R3. The edge's
// environment is exactly the settings a listener in edge mode is documented to start with
// (packages/envoy/README.md, "Start"; resolveEdgeSettings): its own address and machine id, the
// shared listener's address, the file of its hop token, the Dispatch it asks, the hub and the file
// of the platform token its session connections present, each the stack's own value, none of
// which can carry a list; and the brokers' BROKER_NATS_SERVICES lists the edge's account in one
// entry, of the edge-session kind, whose scope is * (no project). Dispatch answers the token two
// random project keys, and the edge serves both: its client's socket opens, its registration of
// each project's topic is served, and a comment on each project reaches the socket. An edge
// started with ENVOY_EDGE_PROJECTS beside its settings is refused at its start, naming the setting
// and that the edge reads each token's projects from Dispatch. The negative control: a rig that
// starts the edge with one more setting, one naming a fixed project key among them, or with a
// value that is not the stack's own, fails the row naming that setting.
func TestEdgeNoProjectListEdgeStartsWithNoProjectSetting(t *testing.T) {
	t.Parallel()
	first, second := randomProjectKey(t), randomProjectKey(t)
	for second == first {
		second = randomProjectKey(t)
	}
	const session = "ses_edge_no_list"
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{})
	edge := stack.edges[edgeAgentMachineA]

	equals := func(want string) func(string) bool { return func(got string) bool { return got == want } }
	number := func(got string) bool { _, err := strconv.Atoi(got); return err == nil }
	documented := map[string]func(string) bool{
		"PORT":                        equals(strconv.Itoa(edge.port)),
		"ENVOY_LISTEN_HOST":           equals("127.0.0.1"),
		"ENVOY_LISTEN_FD":             number,
		"ENVOY_MACHINE_ID":            equals(edgeAgentMachineA),
		edgeAgentEnvUpstreamURL:       equals(stack.upstream.server.URL),
		edgeAgentEnvUpstreamTokenFile: equals(filepath.Join(stack.dir, edgeAgentMachineA+".hop-token")),
		edgeAgentEnvDispatchURL:       equals(stack.dispatch.URL()),
		"NATS_URLS":                   equals(stack.hub.url),
		bus.ServiceTokenFileEnvVar:    equals(stack.hub.tokens[edgeAgentMachineA]),
	}
	started := map[string]bool{}
	for _, entry := range edge.Cmd.Env {
		name, value, _ := strings.Cut(entry, "=")
		check, known := documented[name]
		switch {
		case !known:
			t.Errorf("the edge was started with %s, which is no setting of a listener in edge mode", entry)
		case started[name]:
			t.Errorf("the edge was started with %s twice", name)
		case !check(value):
			t.Errorf("the edge was started with %s, which is not the stack's own value of %s", entry, name)
		}
		started[name] = true
	}
	for name := range documented {
		if !started[name] {
			t.Errorf("the edge was started with no %s, a setting it is documented to start with", name)
		}
	}

	listed, err := cipherconfig.ParseNATSServices(stack.hub.services)
	if err != nil {
		t.Fatalf("read the hub's BROKER_NATS_SERVICES=%q: %v", stack.hub.services, err)
	}
	var ofEdge []cipherconfig.NATSService
	for _, entry := range listed {
		if entry.Account.Address == edgeAgentAccount(edgeAgentMachineA) {
			ofEdge = append(ofEdge, entry)
		}
	}
	if len(ofEdge) != 1 {
		t.Fatalf("the hub's BROKER_NATS_SERVICES=%q lists the edge's account %s in %d entries, want one", stack.hub.services, edgeAgentAccount(edgeAgentMachineA), len(ofEdge))
	}
	scoped, _, _ := strings.Cut(ofEdge[0].Text, "=")
	if scope := scoped[strings.LastIndexByte(scoped, '/')+1:]; ofEdge[0].Kind != cipherconfig.NATSEdgeSession || scope != "*" || ofEdge[0].AllProjects {
		t.Errorf("the edge's BROKER_NATS_SERVICES entry %q is of the kind %s with the scope %q (all projects %t), want an %s entry whose scope is *, which names no project",
			ofEdge[0].Text, ofEdge[0].Kind, scope, ofEdge[0].AllProjects, cipherconfig.NATSEdgeSession)
	}

	token := newEdgeAgentCredential(t, "ada", "tok-no-list", first, second)
	stack.dispatch.live(t, token)
	client := newEdgeAgentClient()
	socket := client.open(t, edge.port, token, session)
	client.mustRegister(t, edge.port, token, session, issueTopic(first, first+"-1"), issueTopic(second, second+"-1"))
	a, _ := stack.hub.storeIssueEvent(t, first, first+"-1")
	b, _ := stack.hub.storeIssueEvent(t, second, second+"-1")
	socket.awaitDelivered(t, "a comment on "+first+"-1 and on "+second+"-1, projects only Dispatch's answer for token "+token.id+" names, to session "+session+"'s socket", a.EventID, b.EventID)

	refused := startEdgeAgentProcess(t, stack.binary, "an edge started with ENVOY_EDGE_PROJECTS", edgeAgentMachineA,
		append(stack.edgeEnvOf(t, edgeAgentMachineA), edgeAgentEnvEdgeProjects+"="+first)...)
	select {
	case <-refused.Exited:
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the edge started with %s=%s beside its edge settings was still running %s later; it must refuse to start:\n%s",
			edgeAgentEnvEdgeProjects, first, listenerWaitBound(t), refused.Output.String())
	}
	if out := refused.Output.String(); refused.Cmd.ProcessState.Success() || !strings.Contains(out, edgeAgentEnvEdgeProjects) || !strings.Contains(out, "Dispatch") {
		t.Fatalf("the edge started with %s=%s exited %v, want a refusal naming %s and that the edge reads each token's projects from Dispatch:\n%s",
			edgeAgentEnvEdgeProjects, first, refused.Cmd.ProcessState, edgeAgentEnvEdgeProjects, out)
	}
}

// TestEdgeNoProjectListEveryConnectionIsTheAuthServices holds the second clause of R3: every NATS
// connection the edge opens is one the auth service admitted with no stored seed. Ready, before
// any socket, the edge holds no connection of its own; with two sockets of two tokens open, the
// hub lists exactly two connections the edge named, each authorized by the auth service as
// edge-session/<machine>/<session>; and an edge started with NATS_NKEY_SEED or
// NATS_NKEY_SEED_FILE beside its settings refuses to start, naming the setting. Control: each
// socket's session receives a comment through its connection.
func TestEdgeNoProjectListEveryConnectionIsTheAuthServices(t *testing.T) {
	t.Parallel()
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{})
	edge := stack.edges[edgeAgentMachineA]
	// edgeConnections is every connection in state the edge named (natsgo.Name carries its machine
	// id), with the user the hub authorized it as.
	edgeConnections := func(t *testing.T, state string) []string {
		t.Helper()
		var users []string
		for _, connection := range stack.hub.connections(t, state) {
			if strings.Contains(connection.Name, edgeAgentMachineA) || strings.HasPrefix(connection.AuthorizedUser, "edge-session/") {
				users = append(users, connection.Name+" as "+connection.AuthorizedUser)
			}
		}
		slices.Sort(users)
		return users
	}
	if held := edgeConnections(t, "all"); len(held) > 0 {
		t.Errorf("the edge, ready and holding no socket, holds connections of its own: %q", held)
	}

	project := randomProjectKey(t)
	var want []string
	for i, session := range []string{"ses_edge_conn_a", "ses_edge_conn_b"} {
		credential := newEdgeAgentCredential(t, "ada", "tok-conn-"+session, project)
		stack.dispatch.live(t, credential)
		client := newEdgeAgentClient()
		socket := client.open(t, edge.port, credential, session)
		issue := project + "-" + string(rune('1'+i))
		client.mustRegister(t, edge.port, credential, session, issueTopic(project, issue))
		item, _ := stack.hub.storeIssueEvent(t, project, issue)
		socket.awaitDelivered(t, "a comment on "+issue+" to session "+session+"'s socket", item.EventID)
		want = append(want, "envoy-listener edge "+edgeAgentMachineA+" session "+session+" as "+edgeUser(edgeAgentMachineA, session))
	}
	slices.Sort(want)
	if got := edgeConnections(t, "open"); !slices.Equal(got, want) {
		t.Errorf("the hub lists the edge's open connections as %q, want exactly %q: one for each socket's session, each the auth service's edge-session user", got, want)
	}

	seedFile := filepath.Join(t.TempDir(), "nkey-seed")
	if err := os.WriteFile(seedFile, []byte("SUAEXAMPLESEEDTHATISNOSEED"), 0o600); err != nil {
		t.Fatalf("write the seed file: %v", err)
	}
	for _, row := range []struct{ setting, value string }{
		{bus.NkeySeedEnvVar, "SUAEXAMPLESEEDTHATISNOSEED"},
		{"NATS_NKEY_SEED_FILE", seedFile},
	} {
		t.Run(row.setting, func(t *testing.T) {
			t.Parallel()
			requireEdgeStartRefused(t, stack, edgeAgentMachineA, row.setting, row.value)
		})
	}
}

// TestEdgeNoProjectListPrivateMessageReachesOnlyItsTokensSession holds the third clause of R3 at
// the edge for a private project's messages, which travel in its private form, private.<P>.. Its
// deployment (edgeAgentStack) marks P private: Dispatch's bucket envoy_private_projects holds P's
// key, naming T1's person, and the shared listener reads it (edgeAgentStackOptions.private), so its
// view reads P private and its hold carries P's messages in that form. Token T1 sees P and token T2
// sees only Q, and each one's session has its socket open on the edge through the row. T2's
// registration following P is refused topic_not_in_project, and its socket on T1's session is
// refused session_not_bound. Then Dispatch stores a comment on P's issue, which T1's session
// follows, and a message of P to each session on its own agent subject, as the send route stores a
// send that names P (storeMessageTo), each in P's private form, which the stream is read to hold:
// T1's socket receives the comment and its message, and T2's socket, which receives a comment on Q
// stored after them, receives no frame of P. The negative control is a hold that lets P's message
// through to any token: a consumer filter that carries every project's private form for every
// session (privateFilterProjects) beside a frame rule that judges a private frame by its public
// form alone (limitedFrameVerdict); T2's socket then receives P's message to its session, and the
// row fails naming it.
func TestEdgeNoProjectListPrivateMessageReachesOnlyItsTokensSession(t *testing.T) {
	t.Parallel()
	p, q := randomProjectKey(t), randomProjectKey(t)
	for q == p {
		q = randomProjectKey(t)
	}
	const seesP, seesQ = "ses_edge_reach_p", "ses_edge_reach_q"
	t1 := newEdgeAgentCredential(t, "ada", "tok-reach-p", p)
	t2 := newEdgeAgentCredential(t, "bea", "tok-reach-q", q)
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{private: map[string][]string{p: {t1.owner}}})
	edge := stack.edges[edgeAgentMachineA]
	stack.dispatch.live(t, t1)
	stack.dispatch.live(t, t2)
	c1, c2 := newEdgeAgentClient(), newEdgeAgentClient()
	socket1 := c1.open(t, edge.port, t1, seesP)
	c1.mustRegister(t, edge.port, t1, seesP, issueTopic(p, p+"-1"))
	socket2 := c2.open(t, edge.port, t2, seesQ)
	c2.mustRegister(t, edge.port, t2, seesQ, issueTopic(q, q+"-1"))

	status, body := c2.register(t, edge.port, t2, seesQ, issueTopic(q, q+"-1"), issueTopic(p, p+"-1"))
	requireEdgeRefusalReason(t, status, body, http.StatusForbidden, edgeTopicNotInProject, "session "+seesQ+"'s registration with token "+t2.id+" following project "+p)
	if _, response, err := c2.dial(t, edge.port, bearer(t2.token), seesP); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Errorf("token %s's socket on session %s, which token %s registered = %v (%s), want 403 %s", t2.id, seesP, t1.id, err, describeUpgrade(response), listenerwire.EdgeReasonSessionNotBound)
	}

	comment, commentSeq := stack.hub.storeIssueEvent(t, p, p+"-1")
	toSeesP, toSeesPSeq := stack.hub.storeMessageTo(t, p, seesP)
	toSeesQ, toSeesQSeq := stack.hub.storeMessageTo(t, p, seesQ)
	for _, stored := range []struct {
		what string
		seq  uint64
		item contracts.Envelope
	}{
		{what: "the comment on " + p + "-1", seq: commentSeq, item: comment},
		{what: "the message of " + p + " to " + seesP, seq: toSeesPSeq, item: toSeesP},
		{what: "the message of " + p + " to " + seesQ, seq: toSeesQSeq, item: toSeesQ},
	} {
		if got, want := stack.hub.storedSubject(t, stored.seq), contracts.PrivateSubject(p, stored.item.Topic); got != want {
			t.Fatalf("the stream holds %s on %s, want its private form %s", stored.what, got, want)
		}
	}
	sentinel, _ := stack.hub.storeIssueEvent(t, q, q+"-1")
	socket1.awaitDelivered(t, "the comment on "+p+"-1 and the message of "+p+" to session "+seesP+" of token "+t1.id+", each in "+p+"'s private form",
		comment.EventID, toSeesP.EventID)
	socket2.awaitDelivered(t, "the comment on "+q+"-1 stored after "+p+"'s messages, to session "+seesQ+" of token "+t2.id, sentinel.EventID)
	testwait.Span(t, stateQuiet, "a message that never reaches a session leaves no event to wait for; the later message of Q has arrived, and the row watches past the relay's receipt wait for a late one")
	for _, unseen := range []struct{ what, eventID string }{
		{what: "the comment on " + p + "-1", eventID: comment.EventID},
		{what: "the message of " + p + " to its own session", eventID: toSeesQ.EventID},
	} {
		if n := socket2.count(unseen.eventID); n > 0 {
			t.Errorf("session %s of token %s, which sees only %s, received %s, stored in %s's private form, %d times", seesQ, t2.id, q, unseen.what, p, n)
		}
	}
	if late := socket2.ofProjectAfter(p, time.Time{}); len(late) > 0 {
		t.Errorf("session %s of token %s, which sees only %s, received %d frames of %s: %v", seesQ, t2.id, q, len(late), p, late)
	}
}
