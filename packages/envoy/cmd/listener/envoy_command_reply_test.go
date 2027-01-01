package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// c-reply parts (2) to (4) and c-writes part (9) of INFRA-3469: the envoy command, built with
// the testhooks tag, in an agent session whose fake socket (local contract draft 11) names the
// session and its reply_address, against this head's listener handlers. A proxy in front of the
// handlers signs each request with the named token of the session whose command it carries, so
// the handlers' own checks (taskSubagentRegistered, sessionNotBound, the publish families) decide.
func TestEnvoyCommandReplyAddressWithTheHeadsListener(t *testing.T) {
	t.Parallel()
	const (
		owner = "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f"
		peer  = "7f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
		other = "0e9d8c7b-6a59-4847-a635-241302f1e0d9"
		team  = "notifications.team.example"
	)
	alias := func(session, child string) string {
		return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(session)) + "~" + child
	}
	child, unregistered, othersChild := alias(owner, "task"), alias(owner, "unknown"), alias(other, "task")
	rig := newEdgeRigServing(t, []string{"PRIV"})
	ownerRelay := startSessionStandIn(t, rig.url, owner, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	startSessionStandIn(t, rig.url, other, answerDone)
	proxy := func(session string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			signed := rig.caller.Signed(t, r.Method, listenerBrokerOrigin+r.URL.EscapedPath(), rig.namedToken(session, "PRIV"))
			r.Host = strings.TrimPrefix(listenerBrokerOrigin, "http://")
			for _, key := range []string{"Authorization", "DPoP"} {
				r.Header.Set(key, signed.Header.Get(key))
			}
			rig.handler.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	urls := map[string]string{owner: proxy(owner), peer: proxy(peer), other: proxy(other)}
	callers := map[string]*listenerclient.Caller{}
	for session, topics := range map[string][]string{owner: {"notifications.agent." + child}, peer: {team}, other: {"notifications.agent." + othersChild}} {
		c, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: urls[session], Bearer: rig.namedToken(session, "PRIV"), UserAgent: "envoy/test registration"})
		if err != nil {
			t.Fatal(err)
		}
		callers[session] = c
		answer, err := c.Subscribe(t.Context(), listenerwire.SubscribeRequest{SessionID: session, Topics: topics, Capabilities: []string{"aside"}, SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "envoy-command-" + session}})
		if err != nil || (session != peer && !answer.Value.SubagentDirect) {
			t.Fatalf("registration of %s = %s, %v", session, answer.Raw, err)
		}
	}
	bin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy", Dir: "../envoy", Flags: []string{"-tags", "testhooks"}})
	broker := listenerclienttest.NewBroker(t)
	type run struct {
		exit           int
		stdout, stderr string
	}
	envoy := func(session, member string, args ...string) run {
		t.Helper()
		socket := agentsockettest.New(t)
		socket.Script(http.MethodGet, "/session", agentsockettest.Session(session, `,"connected":true,"topics":[],"refused":[]`+member))
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s",
			"ENVOY_URL=" + urls[session], "ENVOY_AGENT_SOCKET=" + socket.Path}
		for _, name := range []string{"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_URL"} {
			cmd.Env = append(cmd.Env, name+"="+broker.Lookup(name))
		}
		cmd.Stdin = strings.NewReader("hello from " + session)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		result := run{stdout: stdout.String(), stderr: stderr.String()}
		if errors.As(err, &exit) {
			result.exit = exit.ExitCode()
		} else if err != nil {
			t.Fatalf("run envoy: %v", err)
		}
		return result
	}
	eventOf := func(what string, r run) string {
		t.Helper()
		var answer struct {
			EventID string `json:"event_id"`
		}
		if r.exit != 0 || json.Unmarshal([]byte(r.stdout), &answer) != nil || answer.EventID == "" {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want exit 0 and the listener's receipt", what, r.exit, r.stdout, r.stderr)
		}
		return answer.EventID
	}
	send := func(member, to string) run {
		return envoy(owner, member, "session", "send", to, "--message-file", "-", "--json")
	}
	marker := func(what string) {
		t.Helper()
		event := eventOf(what+": the marker send", send("", peer))
		peerRelay.noneBefore(t, contracts.Envelope{EventID: event})
	}

	// Part (2): the registered alias is the source, the listener takes it, and a reply to the
	// alias reaches the calling subagent through its owner's relay.
	event := eventOf("part (2)", send(`,"reply_address":"`+child+`"`, peer))
	frame := peerRelay.receive(t, 1)[0].item
	if frame.EventID != event || frame.SourceSession != child || frame.Topic != "notifications.agent."+peer {
		t.Fatalf("part (2): frame %+v; want %s from %s on notifications.agent.%s", frame, event, child, peer)
	}
	reply, err := callers[peer].Send(t.Context(), listenerwire.SendRequest{TargetSession: child, MessageBody: listenerwire.MessageBody{SourceSession: peer, Message: "reply", IdempotencyKey: "reply-to-child"}})
	if err != nil {
		t.Fatalf("part (2): the reply to %s: %v", child, err)
	}
	if got := ownerRelay.receive(t, 1)[0].item; got.EventID != reply.Value.EventID || got.Topic != "notifications.agent."+child {
		t.Fatalf("part (2): the owner's relay got %+v; want the reply %s on notifications.agent.%s", got, reply.Value.EventID, child)
	}

	// Parts (3) and (4): an alias its owner did not register, and another owner's alias sent with
	// this owner's credential, are each refused with 403, exit 1 and no delivery.
	for _, tc := range []struct{ part, source string }{{"part (3)", unregistered}, {"part (4)", othersChild}} {
		r := send(`,"reply_address":"`+tc.source+`"`, peer)
		if r.exit != 1 || r.stdout != "" || !strings.Contains(r.stderr, `"status":403`) {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want exit 1 with the listener's 403", tc.part, r.exit, r.stdout, r.stderr)
		}
		marker(tc.part)
	}

	// c-writes part (9): a publish to an ordinary topic delivers once; each refused family exits 1
	// with the listener's reason and delivers nothing.
	published := eventOf("c-writes (9)", envoy(owner, "", "topic", "publish", team, "--message-file", "-", "--json"))
	if got := peerRelay.receive(t, 1)[0].item; got.EventID != published {
		t.Fatalf("c-writes (9): the peer got %+v; want the publication %s", got, published)
	}
	conn := testnats.Connect(t, rig.url)
	for _, tc := range []struct{ topic, reason string }{
		{"notifications.agent." + peer, "cannot publish to agent topics"},
		{"notifications.envoy.example", "cannot publish to notifications.envoy. topics"},
		{"notifications.dispatch.example", "cannot publish to notifications.dispatch. topics"},
		{"notifications.teamx.deploy", "no stream subject captures notifications.teamx.deploy"},
	} {
		probe, err := conn.SubscribeSync(tc.topic)
		if err != nil {
			t.Fatal(err)
		}
		r := envoy(owner, "", "topic", "publish", tc.topic, "--message-file", "-", "--json")
		if r.exit != 1 || r.stdout != "" || !strings.Contains(strings.ToLower(r.stderr), tc.reason) {
			t.Errorf("c-writes (9) %s: exit %d, stdout %q, stderr %q; want exit 1 with %q", tc.topic, r.exit, r.stdout, r.stderr, tc.reason)
		}
		nothingHeardBefore(t, probe, "the refused publish to "+tc.topic)
		_ = probe.Unsubscribe()
	}
	marker("c-writes (9)")
}
