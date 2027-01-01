package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// envoyRun is one run of the envoy command: its exit code and its output.
type envoyRun struct {
	exit           int
	stdout, stderr string
}

// envoyCommandRig runs the envoy command, built with the testhooks tag, as a session whose fake
// socket (local contract draft 11) names it, against this head's listener handlers. A proxy in
// front of the handlers signs each request with the token of the session whose command it
// carries, so the handlers' own checks (taskSubagentRegistered, sessionNotBound, the publish
// families) decide.
type envoyCommandRig struct {
	t        *testing.T
	urls     map[string]string
	requests map[string]*atomic.Int64
	callers  map[string]*listenerclient.Caller
	bin      string
	broker   *listenerclienttest.Broker
}

func newEnvoyCommandRig(t *testing.T, rig *edgeRig, token func(session string) string, sessions ...string) *envoyCommandRig {
	t.Helper()
	r := &envoyCommandRig{t: t, urls: map[string]string{}, requests: map[string]*atomic.Int64{}, callers: map[string]*listenerclient.Caller{}}
	for _, session := range sessions {
		counted := &atomic.Int64{}
		r.requests[session] = counted
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			counted.Add(1)
			signed := rig.caller.Signed(t, req.Method, listenerBrokerOrigin+req.URL.EscapedPath(), token(session))
			req.Host = strings.TrimPrefix(listenerBrokerOrigin, "http://")
			for _, key := range []string{"Authorization", "DPoP"} {
				req.Header.Set(key, signed.Header.Get(key))
			}
			rig.handler.ServeHTTP(w, req)
		}))
		t.Cleanup(server.Close)
		r.urls[session] = server.URL
		c, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: server.URL, Bearer: token(session), UserAgent: "envoy/test registration"})
		if err != nil {
			t.Fatal(err)
		}
		r.callers[session] = c
	}
	r.bin = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy", Dir: "../envoy", Flags: []string{"-tags", "testhooks"}})
	r.broker = listenerclienttest.NewBroker(t)
	return r
}

// register registers session with topics as a consumer-delivery session and answers the
// listener's answer.
func (r *envoyCommandRig) register(session string, topics ...string) listenerwire.SubscribeResponse {
	r.t.Helper()
	answer, err := r.callers[session].Subscribe(r.t.Context(), listenerwire.SubscribeRequest{SessionID: session, Topics: topics, Capabilities: []string{"aside"}, SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "envoy-command-" + session}})
	if err != nil {
		r.t.Fatalf("registration of %s with %v = %s, %v", session, topics, answer.Raw, err)
	}
	return answer.Value
}

// run runs the envoy command with args as session, whose socket GET /session answer carries
// member after its other fields, with "hello from <session>" on stdin.
func (r *envoyCommandRig) run(session, member string, args ...string) envoyRun {
	r.t.Helper()
	socket := agentsockettest.New(r.t)
	socket.Script(http.MethodGet, "/session", agentsockettest.Session(session, `,"connected":true,"topics":[],"refused":[]`+member))
	cmd := exec.Command(r.bin, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + r.t.TempDir(), "TMPDIR=" + r.t.TempDir(), "ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s",
		"ENVOY_URL=" + r.urls[session], "ENVOY_AGENT_SOCKET=" + socket.Path}
	for _, name := range []string{"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_URL"} {
		cmd.Env = append(cmd.Env, name+"="+r.broker.Lookup(name))
	}
	cmd.Stdin = strings.NewReader("hello from " + session)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	result := envoyRun{stdout: stdout.String(), stderr: stderr.String()}
	if errors.As(err, &exit) {
		result.exit = exit.ExitCode()
	} else if err != nil {
		r.t.Fatalf("run envoy: %v", err)
	}
	return result
}

// receipt answers the event_id of a run that exited 0 with the listener's receipt, and fails
// the test for any other run.
func (r *envoyCommandRig) receipt(what string, run envoyRun) string {
	r.t.Helper()
	var answer struct {
		EventID string `json:"event_id"`
	}
	if run.exit != 0 || json.Unmarshal([]byte(run.stdout), &answer) != nil || answer.EventID == "" {
		r.t.Fatalf("%s: exit %d, stdout %q, stderr %q; want exit 0 and the listener's receipt", what, run.exit, run.stdout, run.stderr)
	}
	return answer.EventID
}

// c-reply parts (2) to (4) of INFRA-3469, at an edge listener of PRIV, where a session's
// registration names its task subagents: the reply_address of the socket is the source of a
// send only when its owner registered it.
func TestEnvoyCommandReplyAddressWithTheHeadsListener(t *testing.T) {
	t.Parallel()
	const (
		owner = "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f"
		peer  = "7f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
		other = "0e9d8c7b-6a59-4847-a635-241302f1e0d9"
	)
	alias := func(session, child string) string {
		return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(session)) + "~" + child
	}
	child, unregistered, othersChild := alias(owner, "task"), alias(owner, "unknown"), alias(other, "task")
	rig := newEdgeRigServing(t, []string{"PRIV"})
	ownerRelay := startSessionStandIn(t, rig.url, owner, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	startSessionStandIn(t, rig.url, other, answerDone)
	env := newEnvoyCommandRig(t, rig, func(session string) string { return rig.namedToken(session, "PRIV") }, owner, peer, other)
	for session, topics := range map[string][]string{owner: {"notifications.agent." + child}, peer: nil, other: {"notifications.agent." + othersChild}} {
		if answer := env.register(session, topics...); session != peer && !answer.SubagentDirect {
			t.Fatalf("registration of %s = %+v; want subagent_direct", session, answer)
		}
	}
	send := func(member, to string) envoyRun {
		return env.run(owner, member, "session", "send", to, "--message-file", "-", "--json")
	}
	marker := func(what string) {
		t.Helper()
		event := env.receipt(what+": the marker send", send("", peer))
		peerRelay.noneBefore(t, contracts.Envelope{EventID: event})
	}

	// Part (2): the registered alias is the source, the listener takes it, and a reply to the
	// alias reaches the calling subagent through its owner's relay.
	event := env.receipt("part (2)", send(`,"reply_address":"`+child+`"`, peer))
	frame := peerRelay.receive(t, 1)[0].item
	if frame.EventID != event || frame.SourceSession != child || frame.Topic != "notifications.agent."+peer {
		t.Fatalf("part (2): frame %+v; want %s from %s on notifications.agent.%s", frame, event, child, peer)
	}
	reply, err := env.callers[peer].Send(t.Context(), listenerwire.SendRequest{TargetSession: child, MessageBody: listenerwire.MessageBody{SourceSession: peer, Message: "reply", IdempotencyKey: "reply-to-child"}})
	if err != nil {
		t.Fatalf("part (2): the reply to %s: %v", child, err)
	}
	if got := ownerRelay.receive(t, 1)[0].item; got.EventID != reply.Value.EventID || got.Topic != "notifications.agent."+child {
		t.Fatalf("part (2): the owner's relay got %+v; want the reply %s on notifications.agent.%s", got, reply.Value.EventID, child)
	}

	// Part (3): an alias of this owner that the owner did not register: the listener answers 403
	// from taskSubagentRegistered, the command exits 1, and nothing is delivered.
	r := send(`,"reply_address":"`+unregistered+`"`, peer)
	if r.exit != 1 || r.stdout != "" || !strings.Contains(r.stderr, `"status":403`) || !strings.Contains(strings.ToLower(r.stderr), "has not registered this task subagent address") {
		t.Fatalf("part (3): exit %d, stdout %q, stderr %q; want exit 1 with the listener's 403 from taskSubagentRegistered", r.exit, r.stdout, r.stderr)
	}
	marker("part (3)")

	// Part (4): an alias that another owner registered, with this owner's credential. The command
	// refuses it before any request (the owner check of listenerclient, CREDENTIAL_SESSION_MISMATCH),
	// exits 1 and sends nothing. The listener's own check, sessionNotBound, refuses the same send
	// with 403 when a request carries it.
	before := env.requests[owner].Load()
	r = send(`,"reply_address":"`+othersChild+`"`, peer)
	if sent := env.requests[owner].Load() - before; r.exit != 1 || r.stdout != "" || !strings.Contains(r.stderr, `"code":"CREDENTIAL_SESSION_MISMATCH"`) || sent != 0 {
		t.Fatalf("part (4): exit %d, stdout %q, stderr %q, %d listener requests; want exit 1, CREDENTIAL_SESSION_MISMATCH and no request", r.exit, r.stdout, r.stderr, sent)
	}
	body, err := json.Marshal(listenerwire.SendRequest{TargetSession: peer, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: othersChild, Message: "from another owner's alias", IdempotencyKey: "another-owners-alias"}})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := http.Post(env.urls[owner]+"/v1/messages/send", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("part (4): the send with another owner's alias: %v", err)
	}
	said, _ := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(string(said), "may not act as "+other) {
		t.Fatalf("part (4): the listener answered %d %s to another owner's alias with this owner's credential; want 403 from sessionNotBound", answer.StatusCode, said)
	}
	marker("part (4)")
}

// c-writes part (9) and c-reply part (9) of INFRA-3469, at a listener in the house, where a session publishes to any
// team topic (an edge listener takes only the role subjects of its projects): a publish to an
// ordinary topic delivers once, and each refused family exits 1 with the listener's reason and
// delivers nothing.
func TestEnvoyCommandPublishFamiliesWithTheHeadsListener(t *testing.T) {
	t.Parallel()
	const (
		publisher = "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f"
		peer      = "7f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
		other     = "0e9d8c7b-6a59-4847-a635-241302f1e0d9"
		team      = "notifications.team.example"
	)
	rig := newEdgeRigServing(t, nil)
	startSessionStandIn(t, rig.url, publisher, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	env := newEnvoyCommandRig(t, rig, func(session string) string { return rig.personToken(session) }, publisher, peer)
	env.register(publisher)
	env.register(peer, team)
	publish := func(topic string) envoyRun {
		return env.run(publisher, "", "topic", "publish", topic, "--message-file", "-", "--json")
	}
	published := env.receipt("c-writes (9)", publish(team))
	if got := peerRelay.receive(t, 1)[0].item; got.EventID != published || got.SourceSession != publisher {
		t.Fatalf("c-writes (9): the peer got %+v; want the publication %s from %s", got, published, publisher)
	}
	// c-reply part (9) at the head's listener: with a reply_address alias on the socket, a topic
	// publish still names the session, and the listener takes it (it refuses a publish from an
	// alias with 403).
	alias := contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(publisher)) + "~task"
	aliased := env.receipt("c-reply (9)", env.run(publisher, `,"reply_address":"`+alias+`"`, "topic", "publish", team, "--message-file", "-", "--json"))
	if got := peerRelay.receive(t, 1)[0].item; got.EventID != aliased || got.SourceSession != publisher {
		t.Fatalf("c-reply (9): the peer got %+v; want the publication %s from %s, not from the alias", got, aliased, publisher)
	}
	// Each probe's marker goes to the probed subject itself, so the agent subject probed is that of
	// a session with no relay here: a marker on the peer's subject would reach the peer's relay.
	conn := testnats.Connect(t, rig.url)
	for _, tc := range []struct{ topic, reason string }{
		{"notifications.agent." + other, "cannot publish to agent topics"},
		{"notifications.envoy.example", "cannot publish to notifications.envoy. topics"},
		{"notifications.dispatch.example", "cannot publish to notifications.dispatch. topics"},
		{"notifications.teamx.deploy", "no stream subject captures notifications.teamx.deploy"},
	} {
		probe, err := conn.SubscribeSync(tc.topic)
		if err != nil {
			t.Fatal(err)
		}
		r := publish(tc.topic)
		if r.exit != 1 || r.stdout != "" || !strings.Contains(strings.ToLower(r.stderr), tc.reason) {
			t.Errorf("c-writes (9) %s: exit %d, stdout %q, stderr %q; want exit 1 with %q", tc.topic, r.exit, r.stdout, r.stderr, tc.reason)
		}
		nothingHeardBefore(t, probe, "the refused publish to "+tc.topic)
		_ = probe.Unsubscribe()
	}
	// The marker: a second publish to the team topic is the next frame the peer gets, so none of
	// the refused publishes reached it.
	marker := env.receipt("c-writes (9): the marker publish", publish(team))
	peerRelay.noneBefore(t, contracts.Envelope{EventID: marker})
}
