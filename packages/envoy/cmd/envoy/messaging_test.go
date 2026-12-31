package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	sessionA = agentsessiontest.SessionA
	sessionB = agentsessiontest.SessionB
	sessionC = agentsessiontest.SessionC
	topic    = "notifications.team.example"
)

type call struct {
	exit           int
	stdout, stderr string
	took           time.Duration
}

func (c call) problem(t *testing.T) map[string]any {
	t.Helper()
	var problem map[string]any
	if err := json.Unmarshal([]byte(c.stderr), &problem); err != nil {
		t.Fatalf("stderr %q is no JSON problem: %v", c.stderr, err)
	}
	return problem
}

func runEnvoy(t *testing.T, bin string, env map[string]string, stdin string, args ...string) call {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir()}
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	result := call{stdout: stdout.String(), stderr: stderr.String(), took: time.Since(start)}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		result.exit = exit.ExitCode()
	case err != nil:
		t.Fatalf("run envoy: %v", err)
	}
	return result
}

func rigEnvoy(t *testing.T, r *envoyopstest.Rig, ancestry, stdin string, args ...string) call {
	t.Helper()
	env := map[string]string{"ENVOY_TEST_ANCESTRY": ancestry, "ENVOY_TEST_SOCKET_TIMEOUT": "2s"}
	for name, value := range r.Env {
		env[name] = value
	}
	return runEnvoy(t, cmdtest.Build(t, "envoy", "testhooks"), env, stdin, args...)
}

func requestBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("request body %q: %v", raw, err)
	}
	return body
}

func scriptMessages(r *envoyopstest.Rig) {
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-2","recipients":1}`})
}

func send(t *testing.T, r *envoyopstest.Rig, ancestry, target string, extra ...string) call {
	t.Helper()
	return rigEnvoy(t, r, ancestry, "hello", append([]string{"session", "send", target, "--message-file", "-", "--idempotency-key", "key-1", "--json"}, extra...)...)
}

func expectFailure(t *testing.T, c call, exit int, code string) map[string]any {
	t.Helper()
	if c.exit != exit || c.stdout != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d and no stdout", c.exit, c.stdout, c.stderr, exit)
	}
	problem := c.problem(t)
	if problem["code"] != code {
		t.Fatalf("problem %v; want code %s", problem, code)
	}
	return problem
}

func expectNothingSent(t *testing.T, r *envoyopstest.Rig) {
	t.Helper()
	if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
		t.Errorf("%d listener requests or trades (%q); want none", got, r.Broker.Sessions())
	}
}

func TestCommandReplyAddress(t *testing.T) {
	for _, tc := range agentsockettest.ReplyAddressCases(sessionA, listenerclienttest.TaskAlias(sessionA, "task")) {
		t.Run(tc.Name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, tc.Member))
			r.Env["OMP_SESSION_ID"], r.Env["AGENT_SECRETS_SESSION"] = sessionC, sessionC
			scriptMessages(r)
			self := rigEnvoy(t, r, "omp", "", "session", "view", "--self", "--json")
			var shown map[string]any
			if self.exit != 0 || json.Unmarshal([]byte(self.stdout), &shown) != nil {
				t.Fatalf("session view --self: exit %d, %q, %q", self.exit, self.stdout, self.stderr)
			}
			want := any(tc.Direct)
			if tc.Direct == "" {
				want = nil
			}
			if shown["credential_session"] != sessionA || shown["reply_address"] != want {
				t.Errorf("session view --self = %v; want credential_session %s and reply_address %v", shown, sessionA, want)
			}
			if c := send(t, r, "omp", sessionB); c.exit != 0 {
				t.Fatalf("session send: exit %d, %q", c.exit, c.stderr)
			}
			if c := rigEnvoy(t, r, "omp", "hello", "topic", "publish", topic, "--message-file", "-", "--idempotency-key", "key-2"); c.exit != 0 {
				t.Fatalf("topic publish: exit %d, %q", c.exit, c.stderr)
			}
			sent := requestBody(t, r.Requests("/v1/messages/send")[0].Body)
			if source, named := sent["source_session"]; tc.Direct == "" && named || tc.Direct != "" && source != tc.Direct || sent["source"] != "agent" || sent["message"] != "hello" {
				t.Errorf("send body %v; want source agent, message hello and source_session %q (none when empty)", sent, tc.Direct)
			}
			published := requestBody(t, r.Requests("/v1/messages/publish")[0].Body)
			if published["source_session"] != sessionA || published["source"] != "agent" {
				t.Errorf("publish body %v; want the owner %s", published, sessionA)
			}
			if got := r.Broker.Sessions(); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != sessionA }) {
				t.Errorf("trades named %q; want only %s", got, sessionA)
			}
		})
	}
}

func TestCommandFailedRegistrationSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		answer     agentsockettest.Answer
	}{
		{"registration_error", "REGISTRATION_FAILED", envoyopstest.SocketSession(sessionA, `,"registration_error":"not connected to Envoy"`)},
		{"GET /session refused", "no_session", agentsockettest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"no_session","error":"waiting"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", tc.answer)
			scriptMessages(r)
			expectFailure(t, send(t, r, "omp", sessionB), 1, tc.code)
			expectNothingSent(t, r)
		})
	}
}

func TestCommandSocketNeverFallsBack(t *testing.T) {
	t.Run("at startup", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
		r.Env["OMP_SESSION_ID"], r.Env["AGENT_SECRETS_SESSION"] = sessionB, sessionC
		r.Socket.Stop()
		scriptMessages(r)
		expectFailure(t, send(t, r, "omp", sessionB), 1, "not_connected")
		expectNothingSent(t, r)
	})
	t.Run("on reconnect", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
		scriptMessages(r)
		expectFailure(t, send(t, r, "omp", sessionC), 1, "SESSION_CHANGED")
		if got := r.Requests("/v1/messages/send"); len(got) != 0 {
			t.Errorf("%d sends; want none", len(got))
		}
	})
}

var localWriteCalls = map[string][]string{
	"/subscribe":   {"topic", "follow", topic, "--json"},
	"/unsubscribe": {"topic", "unfollow", topic, "--json"},
	"/role":        {"role", "claim", "example-lead", "--json"},
}

func TestCommandSessionChange(t *testing.T) {
	t.Run("inbox", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
		r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","from":"agent:` + sessionB + `","text":"for B"}]}`})
		expectFailure(t, rigEnvoy(t, r, "omp", "", "inbox", "view", "--json"), 1, "SESSION_CHANGED")
		if got := r.SocketRequests("/inbox"); len(got) != 0 {
			t.Errorf("%d inbox reads; want none", len(got))
		}
	})
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{}`})
			expectFailure(t, rigEnvoy(t, r, "omp", "", localWriteCalls[route]...), 1, "SESSION_CHANGED")
			if got := r.SocketRequests(route); len(got) != 0 {
				t.Errorf("%d writes to %s; want none", len(got), route)
			}
		})
	}
}

func TestCommandFirstBinding(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", agentsockettest.FirstBindingStarts()[0], envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + topic + `"],"already":[],"refused":[],"warnings":[]}`})
	expectFailure(t, rigEnvoy(t, r, "omp", "", localWriteCalls["/subscribe"]...), 1, "no_session")
	expectFailure(t, rigEnvoy(t, r, "omp", "", localWriteCalls["/subscribe"]...), 1, "SESSION_CHANGED")
	if got := r.SocketRequests("/subscribe"); len(got) != 0 {
		t.Errorf("%d writes; want none", len(got))
	}
}

func TestCommandLostLocalWrite(t *testing.T) {
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{}`})
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "", localWriteCalls[route]...), outcomeUnknown, "OUTCOME_UNKNOWN")
			if problem["applied"] != "unknown" {
				t.Errorf("problem %v; want applied unknown", problem)
			}
			if got := r.SocketRequests(route); len(got) != 1 {
				t.Errorf("%d writes to %s; want exactly one", len(got), route)
			}
		})
	}
}

func TestCommandTurnOver(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "go-harness", agentsockettest.Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`})
	scriptMessages(r)
	expectFailure(t, send(t, r, "omp", sessionB), 1, "turn_over")
	expectNothingSent(t, r)
}

func TestCommandGoHarnessLocalWrites(t *testing.T) {
	message := envoyopstest.SocketSession(sessionA, `,"turn_mode":"message","reply_grant":{"recipient":"r-1","delivery":"d-1","route":"envoy.send","destination":"`+sessionB+`"}`)
	over := agentsockettest.Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`}
	assigned := envoyopstest.SocketSession(sessionA, `,"turn_mode":"assigned"`)
	for _, route := range agentsockettest.LocalWrites {
		for _, tc := range []struct {
			name, code string
			answers    []agentsockettest.Answer
			writes     int
		}{
			{"a message turn", "refused", []agentsockettest.Answer{message}, 0},
			{"the turn ends after the first read", "turn_over", []agentsockettest.Answer{assigned, over}, 0},
			{"an assigned turn", "", []agentsockettest.Answer{assigned}, 1},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, "go-harness", tc.answers...)
				r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{"added":[],"already":[],"refused":[],"warnings":[],"removed":[],"kept":[],"role":"example-lead"}`})
				c := rigEnvoy(t, r, "omp", "", localWriteCalls[route]...)
				if tc.code != "" {
					expectFailure(t, c, 1, tc.code)
				} else if c.exit != 0 {
					t.Fatalf("exit %d, %q", c.exit, c.stderr)
				}
				if got := r.SocketRequests(route); len(got) != tc.writes {
					t.Errorf("%d writes to %s; want %d", len(got), route, tc.writes)
				}
				expectNothingSent(t, r)
			})
		}
	}
}

func TestCommandGoHarnessWrites(t *testing.T) {
	sendGrant := `,"turn_mode":"message","reply_grant":{"recipient":"r-1","delivery":"d-1","route":"envoy.send","destination":"` + sessionB + `"}`
	topicGrant := `,"turn_mode":"message","reply_grant":{"recipient":"r-2","delivery":"d-2","route":"envoy.publish","destination":"` + topic + `"}`
	assigned := envoyopstest.SocketSession(sessionA, `,"turn_mode":"assigned"`)
	over := agentsockettest.Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`}
	publish := []string{"topic", "publish", topic, "--message-file", "-", "--json"}
	topicKey := commandGrantKey(t, "r-2", "d-2", "envoy.publish", topic)
	for _, tc := range []struct {
		name      string
		answers   []agentsockettest.Answer
		args      []string
		noBroker  bool
		code, key string
		posts     int
	}{
		{"a publish under a topic grant", []agentsockettest.Answer{envoyopstest.SocketSession(sessionA, topicGrant)}, publish, false, "", topicKey, 1},
		{"a publish with another key", []agentsockettest.Answer{envoyopstest.SocketSession(sessionA, topicGrant)}, append(publish, "--idempotency-key", "other-key"), false, "refused", "", 0},
		{"a broadcast in a message turn", []agentsockettest.Answer{envoyopstest.SocketSession(sessionA, sendGrant)}, []string{"session", "broadcast", "--message-file", "-", "--json"}, false, "BROADCAST_INCOMPLETE", "", 0},
		{"a send whose turn ends after the first read", []agentsockettest.Answer{assigned, over}, []string{"session", "send", sessionB, "--message-file", "-", "--json"}, false, "turn_over", "", 0},
		{"a publish whose turn ends after the first read", []agentsockettest.Answer{assigned, over}, publish, false, "turn_over", "", 0},
		{"a publish that ended", []agentsockettest.Answer{over}, publish, false, "turn_over", "", 0},
		{"a send with no credential", []agentsockettest.Answer{assigned}, []string{"session", "send", sessionB, "--message-file", "-", "--json"}, true, "NOT_SIGNED_IN", "", 0},
		{"a read with no credential", []agentsockettest.Answer{assigned}, []string{"role", "view", "example-lead", "--json"}, true, "NOT_SIGNED_IN", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "go-harness", tc.answers...)
			scriptMessages(r)
			r.Listener.Pages(false, []listenerwire.SessionInfo{{SessionID: sessionB}, {SessionID: sessionC}})
			if tc.noBroker {
				for _, name := range envoyopstest.BrokerVariables {
					delete(r.Env, name)
				}
			}
			c := rigEnvoy(t, r, "omp", "hello", tc.args...)
			if tc.code != "" {
				expectFailure(t, c, 1, tc.code)
			} else if c.exit != 0 {
				t.Fatalf("exit %d, %q", c.exit, c.stderr)
			}
			posts := len(r.Requests("/v1/messages/send")) + len(r.Requests("/v1/messages/publish"))
			if posts != tc.posts {
				t.Errorf("%d messages posted; want %d", posts, tc.posts)
			}
			if tc.key != "" {
				if body := requestBody(t, r.Requests("/v1/messages/publish")[0].Body); body["idempotency_key"] != tc.key || body["topic"] != topic {
					t.Errorf("publish body %v; want the topic grant's key %s", body, tc.key)
				}
			}
		})
	}
}

func commandGrantKey(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := json.Marshal(append([]string{"answer/v1"}, parts...))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:32]
}

func TestCommandGrant(t *testing.T) {
	grant := `,"turn_mode":"message","reply_grant":{"recipient":"r-1","delivery":"d-1","route":"envoy.send","destination":"` + sessionB + `"}`
	want := commandGrantKey(t, "r-1", "d-1", "envoy.send", sessionB)
	rig := func(t *testing.T) *envoyopstest.Rig {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		scriptMessages(r)
		return r
	}
	t.Run("another destination", func(t *testing.T) {
		r := rig(t)
		expectFailure(t, send(t, r, "omp", sessionC), 1, "refused")
		expectNothingSent(t, r)
	})
	t.Run("another key", func(t *testing.T) {
		r := rig(t)
		expectFailure(t, send(t, r, "omp", sessionB), 1, "refused")
		expectNothingSent(t, r)
	})
	t.Run("the grant's key", func(t *testing.T) {
		r := rig(t)
		c := rigEnvoy(t, r, "omp", "hello", "session", "send", sessionB, "--message-file", "-")
		if c.exit != 0 {
			t.Fatalf("exit %d, %q", c.exit, c.stderr)
		}
		if sent := requestBody(t, r.Requests("/v1/messages/send")[0].Body); sent["idempotency_key"] != want {
			t.Errorf("send body %v; want the grant's key %s", sent, want)
		}
	})
	t.Run("an unknown outcome is sent once more with the grant's key", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
		problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", "session", "send", sessionB, "--message-file", "-", "--json"), outcomeUnknown, "SERVER_REFUSED")
		sends := r.Requests("/v1/messages/send")
		if problem["idempotency_key"] != want || len(sends) != 2 {
			t.Fatalf("problem %v after %d sends; want the grant's key after two", problem, len(sends))
		}
		for i, request := range sends {
			if got := requestBody(t, request.Body)["idempotency_key"]; got != want {
				t.Errorf("attempt %d key %v; want the grant's key %s", i+1, got, want)
			}
		}
	})
}

func TestCommandSessionAndTrade(t *testing.T) {
	for _, tc := range []struct {
		name, ancestry, trade, source string
		env                           map[string]string
	}{
		{"C3: a timer names no session", "timer", "", "", nil},
		{"C1: host variables that conflict give one session", "omp", sessionA, sessionA, map[string]string{"OMP_SESSION_ID": sessionA, "DISPATCH_SESSION_ID": sessionB, "AGENT_SECRETS_SESSION": sessionC}},
		{"D1: with no session the broker client names the trade", "timer", sessionC, "", map[string]string{"OMP_SESSION_ID": sessionA, "AGENT_SECRETS_SESSION": sessionC}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t)
			for name, value := range tc.env {
				r.Env[name] = value
			}
			scriptMessages(r)
			if c := send(t, r, tc.ancestry, sessionB); c.exit != 0 {
				t.Fatalf("exit %d, %q", c.exit, c.stderr)
			}
			sent := requestBody(t, r.Requests("/v1/messages/send")[0].Body)
			if source, named := sent["source_session"]; tc.source == "" && named || tc.source != "" && source != tc.source || sent["source"] != "agent" {
				t.Errorf("send body %v; want source agent and source_session %q (none when empty)", sent, tc.source)
			}
			if got := r.Broker.Sessions(); !slices.Equal(got, []string{tc.trade}) {
				t.Errorf("trades named %q; want [%q]", got, tc.trade)
			}
		})
	}
}

func TestCommandCredentialOwner(t *testing.T) {
	t.Run("an alias of another owner", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, `,"reply_address":"`+listenerclienttest.TaskAlias(sessionB, "task")+`"`))
		scriptMessages(r)
		expectFailure(t, send(t, r, "omp", sessionC), 1, "CREDENTIAL_SESSION_MISMATCH")
		if got := r.Listener.Requests(); len(got) != 0 {
			t.Errorf("%d listener requests; want none", len(got))
		}
	})
	t.Run("an alias of the owner", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, `,"reply_address":"`+listenerclienttest.TaskAlias(sessionA, "task")+`"`))
		scriptMessages(r)
		if c := send(t, r, "omp", sessionC); c.exit != 0 || len(r.Requests("/v1/messages/send")) != 1 {
			t.Fatalf("exit %d, %q, %d sends; want one send", c.exit, c.stderr, len(r.Requests("/v1/messages/send")))
		}
	})
	t.Run("control: a bearer bound to another session reaches the listener", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Env["ENVOY_TOKEN"] = "control-token"
		scriptMessages(r)
		r.Listener.Credential("Bearer control-token", sessionB)
		problem := expectFailure(t, send(t, r, "omp", sessionC), 1, "FORBIDDEN")
		if problem["status"] != float64(http.StatusForbidden) || len(r.Requests("/v1/messages/send")) != 1 || len(r.Broker.Sessions()) != 0 {
			t.Errorf("problem %v with %d sends and trades %q; want the listener's 403 after one send and no trade", problem, len(r.Requests("/v1/messages/send")), r.Broker.Sessions())
		}
	})
}

func TestCommandPublishKeep(t *testing.T) {
	flags := map[string][]string{"no flag": nil, "keep false": {"--keep=false"}, "keep true": {"--keep"}}
	for _, tc := range listenerclienttest.KeepCases() {
		t.Run(tc.Name, func(t *testing.T) {
			r := envoyopstest.New(t)
			scriptMessages(r)
			args := append([]string{"topic", "publish", topic, "--message-file", "-", "--idempotency-key", "key-2"}, flags[tc.Name]...)
			if c := rigEnvoy(t, r, "timer", "hello", args...); c.exit != 0 {
				t.Fatalf("exit %d, %q", c.exit, c.stderr)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(r.Requests("/v1/messages/publish")[0].Body, &members); err != nil {
				t.Fatal(err)
			}
			if got := string(members["keep"]); got != tc.Member {
				t.Errorf("keep member %q; want %q", got, tc.Member)
			}
		})
	}
}

func TestCommandBroadcastPreviewThenSend(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	scriptMessages(r)
	r.Listener.Pages(false, []listenerwire.SessionInfo{{SessionID: sessionB}}, []listenerwire.SessionInfo{{SessionID: sessionC}})
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	preview := rigEnvoy(t, r, "omp", "", "session", "broadcast", "--dry-run", "--json")
	var snapshot struct {
		Items []listenerwire.SessionInfo `json:"items"`
		Total int                        `json:"total"`
	}
	if preview.exit != 0 || json.Unmarshal([]byte(preview.stdout), &snapshot) != nil || len(snapshot.Items) != 2 || snapshot.Total != 2 {
		t.Fatalf("preview: exit %d, %q, %q", preview.exit, preview.stdout, preview.stderr)
	}
	if got := r.Requests("/v1/messages/send"); len(got) != 0 {
		t.Fatalf("the preview sent %d messages", len(got))
	}
	joined := "1c9d8f7e-6b5a-4f3e-9d2c-1b0a9f8e7d6c"
	r.Listener.Pages(false, []listenerwire.SessionInfo{{SessionID: sessionC}}, []listenerwire.SessionInfo{{SessionID: joined}})
	c := rigEnvoy(t, r, "omp", "hello", "session", "broadcast", "--message-file", "-", "--invocation-id", invocation, "--json")
	if c.exit != 0 {
		t.Fatalf("broadcast: exit %d, %q", c.exit, c.stderr)
	}
	var result struct {
		InvocationID string `json:"invocation_id"`
		Total        int    `json:"total"`
		Sent         []struct {
			Session string `json:"session_id"`
			Key     string `json:"key"`
		} `json:"sent"`
	}
	if err := json.Unmarshal([]byte(c.stdout), &result); err != nil || result.InvocationID != invocation || result.Total != 2 || len(result.Sent) != 2 {
		t.Fatalf("broadcast output %q: %v", c.stdout, err)
	}
	for i, recipient := range []string{sessionC, joined} {
		key := uuid.NewSHA1(uuid.MustParse(invocation), []byte(recipient)).String()
		if result.Sent[i].Session != recipient || result.Sent[i].Key != key {
			t.Errorf("sent %+v; want %s with key %s", result.Sent[i], recipient, key)
		}
		sent := requestBody(t, r.Requests("/v1/messages/send")[i].Body)
		if sent["target_session"] != recipient || sent["idempotency_key"] != key || sent["source_session"] != sessionA {
			t.Errorf("send body %v; want %s with key %s from %s", sent, recipient, key, sessionA)
		}
	}
	for _, request := range r.Requests("/v1/sessions") {
		if request.Query.Get("exclude_ids") != sessionA || request.Query.Get("machine") != envoyopstest.Machine {
			t.Errorf("list query %v; want the caller excluded and this machine", request.Query)
		}
	}
}

func pageAnswer(total int, next string, items ...string) listenerclienttest.Answer {
	header := http.Header{listenerwire.SessionsTotalHeader: {itoa(total)}}
	if next != "" {
		header.Set("Link", "<"+next+`>; rel="next"`)
	}
	rows := make([]listenerwire.SessionInfo, 0, len(items))
	for _, item := range items {
		rows = append(rows, listenerwire.SessionInfo{SessionID: item})
	}
	body, _ := json.Marshal(rows)
	return listenerclienttest.Answer{Header: header, Body: string(body)}
}

func itoa(n int) string {
	data, _ := json.Marshal(n)
	return string(data)
}

func TestCommandAllSessions(t *testing.T) {
	refilling := listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"1"}}, Body: `{"error":"the session copy is refilling","code":"refilling"}`}
	next := "/v1/sessions?limit=1000&page_token=p2"
	for _, tc := range []struct {
		name    string
		args    []string
		answers []listenerclienttest.Answer
		exit    int
		code    string
		items   int
		reads   int
	}{
		{"sessions come and go", []string{"session", "list", "--all", "--json"}, []listenerclienttest.Answer{pageAnswer(3, next, sessionA, sessionB), pageAnswer(2, "")}, 0, "", 2, 2},
		{"a followed page refills twice", []string{"session", "list", "--all", "--json"}, []listenerclienttest.Answer{pageAnswer(2, next, sessionA), refilling, refilling, pageAnswer(2, "", sessionB)}, 0, "", 2, 4},
		{"one page only", []string{"session", "list", "--all", "--json"}, []listenerclienttest.Answer{pageAnswer(5, "", sessionA, sessionB)}, 1, "ALL_NEEDS_ONE_PAGE", 0, 1},
		{"broadcast while sessions come and go", []string{"session", "broadcast", "--message-file", "-", "--json"}, []listenerclienttest.Answer{pageAnswer(3, next, sessionB), pageAnswer(1, "", sessionC)}, 0, "", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", tc.answers...)
			c := rigEnvoy(t, r, "omp", "hello", tc.args...)
			if got := len(r.Requests("/v1/sessions")); got != tc.reads {
				t.Errorf("%d session reads; want %d", got, tc.reads)
			}
			if tc.exit != 0 {
				problem := expectFailure(t, c, tc.exit, tc.code)
				if hint, _ := problem["hint"].(string); !strings.Contains(hint, "Narrow the selectors") {
					t.Errorf("problem %v does not say to narrow the selectors", problem)
				}
				return
			}
			if c.exit != 0 {
				t.Fatalf("exit %d, %q", c.exit, c.stderr)
			}
			var out struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total"`
				Sent  []json.RawMessage `json:"sent"`
			}
			if err := json.Unmarshal([]byte(c.stdout), &out); err != nil {
				t.Fatalf("output %q: %v", c.stdout, err)
			}
			if got := len(out.Items) + len(out.Sent); got != tc.items || out.Total == got && tc.name != "a followed page refills twice" {
				t.Errorf("output %s; want %d sessions and a total that differs from them", c.stdout, tc.items)
			}
		})
	}
}

func TestCommandSocketBound(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "envoy-silent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "agent.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var held []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			held = append(held, conn)
		}
	}()
	env := map[string]string{"ENVOY_AGENT_SOCKET": path, "HOME": t.TempDir(), "ENVOY_TEST_ANCESTRY": "omp"}
	t.Run("production bound", func(t *testing.T) {
		c := runEnvoy(t, cmdtest.Build(t, "envoy"), env, "", "inbox", "view", "--json")
		expectFailure(t, c, 1, "not_connected")
		if c.took < 10*time.Second || c.took >= 15*time.Second {
			t.Errorf("the plain build gave up after %v; want the 10 s bound", c.took)
		}
	})
	t.Run("test seam", func(t *testing.T) {
		seamed := map[string]string{"ENVOY_TEST_SOCKET_TIMEOUT": "500ms"}
		for name, value := range env {
			seamed[name] = value
		}
		c := runEnvoy(t, cmdtest.Build(t, "envoy", "testhooks"), seamed, "", "inbox", "view", "--json")
		expectFailure(t, c, 1, "not_connected")
		if c.took >= 3*time.Second {
			t.Errorf("the seamed build gave up after %v; want about 500 ms", c.took)
		}
	})
}

func TestSessionCompletion(t *testing.T) {
	r := envoyopstest.New(t)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionA + `"},{"session_id":"` + sessionB + `"}]`})
	for name, value := range r.Env {
		t.Setenv(name, value)
	}
	program := newProgram(migration)
	command, _, err := program.Root.Find([]string{"session", "send"})
	if err != nil {
		t.Fatal(err)
	}
	command.ValidArgsFunction = sessionCompletion()
	var out bytes.Buffer
	program.Root.SetOut(&out)
	program.Run(t.Context(), []string{"__complete", "session", "send", ""})
	if got := out.String(); !strings.Contains(got, sessionA+"\n") || !strings.Contains(got, sessionB+"\n") {
		t.Errorf("completion printed %q; want both sessions", got)
	}
	requests := r.Requests("/v1/sessions")
	if len(requests) != 1 || requests[0].Query.Get("limit") != "20" {
		t.Errorf("completion read %+v; want one read with limit 20", requests)
	}
	if got := r.Broker.Sessions(); len(got) != 0 {
		t.Errorf("completion traded for %q", got)
	}
}

var scenarioVariables = []string{
	"PATH", "HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
	"ENVOY_URL", "ENVOY_TOKEN", "ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND", "ENVOY_MACHINE_ID", "ENVOY_TEST_ANCESTRY",
	"ENVOY_TEST_SOCKET_TIMEOUT", "OMP_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "DISPATCH_SESSION_ID", "AGENT_SECRETS_SESSION",
}

func envoyExit(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("use envoy-exit CODE ARGS...")
	}
	want, err := strconv.Atoi(args[0])
	ts.Check(err)
	cmd := exec.Command(ts.Getenv("CLI_BINARY"), args[1:]...)
	cmd.Dir = ts.Getenv("WORK")
	for _, name := range scenarioVariables {
		if value := ts.Getenv(name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Stdout, cmd.Stderr = ts.Stdout(), ts.Stderr()
	err = cmd.Run()
	got := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		got = exit.ExitCode()
	case err != nil:
		ts.Fatalf("run envoy: %v", err)
	}
	if got != want {
		ts.Fatalf("envoy exited %d, want %d", got, want)
	}
}

func TestMessagingScripts(t *testing.T) {
	clitest.Scripts(t, cmdtest.Build(t, "envoy", "testhooks"), testscript.Params{
		Dir:  filepath.Join("testdata", "messaging"),
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"envoy-exit": envoyExit},
	})
}
