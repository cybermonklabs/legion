package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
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
	"github.com/sjawhar/envoy/agentsocket"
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

// A session change during the inbox read (the first connection reads A and loses the read; the
// next reads B) returns none of B's messages.
func TestCommandSessionChange(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","from":"agent:` + sessionB + `","text":"for B"}]}`})
	expectFailure(t, rigEnvoy(t, r, "omp", "", "inbox", "view", "--json"), 1, "SESSION_CHANGED")
	if got := r.SocketRequests("/inbox"); len(got) != 1 {
		t.Errorf("%d inbox reads; want one, none on B's connection", len(got))
	}
}

// Each local read reads GET /session once (spec R17 P1): the socket's next answer would show
// another session, and the command still sees only the first.
func TestCommandLocalReadReadsTheSessionOnce(t *testing.T) {
	for route, args := range map[string][]string{"/session": {"topic", "list", "--json"}, "/inbox": {"inbox", "view", "--json"}} {
		t.Run(route, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
			if c := rigEnvoy(t, r, "omp", "", args...); c.exit != 0 {
				t.Fatalf("exit %d, %q", c.exit, c.stderr)
			}
			if got := r.SocketRequests("/session"); len(got) != 1 {
				t.Errorf("%d session reads; want one", len(got))
			}
			expectNothingSent(t, r)
		})
	}
}

// Each local write pins the session with one GET /session and reads it again before its Unix POST
// (B02): GET A, GET A gives one local request; GET A, GET B gives SESSION_CHANGED and no write (B09).
func TestCommandLocalWriteReadsTheSessionAgain(t *testing.T) {
	for route, args := range localWriteCalls {
		for _, tc := range []struct {
			name   string
			second string
		}{{"same session", sessionA}, {"another session", sessionB}} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(tc.second, ""))
				r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{"added":[],"already":[],"refused":[],"warnings":[],"removed":[],"kept":[],"role":"example-lead"}`})
				c := rigEnvoy(t, r, "omp", "", args...)
				writes := 1
				if tc.second == sessionA {
					if c.exit != 0 {
						t.Fatalf("exit %d, %q", c.exit, c.stderr)
					}
				} else {
					expectFailure(t, c, 1, "SESSION_CHANGED")
					writes = 0
				}
				if got := r.SocketRequests("/session"); len(got) != 2 {
					t.Errorf("%d session reads; want two, the pin and the write's own", len(got))
				}
				if got := r.SocketRequests(route); len(got) != writes {
					t.Errorf("%d requests to %s; want %d", len(got), route, writes)
				}
				expectNothingSent(t, r)
			})
		}
	}
}

func TestCommandFirstBinding(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", agentsockettest.FirstBindingStarts()[0], envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionA, ""))
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + topic + `"],"already":[],"refused":[],"warnings":[]}`})
	expectFailure(t, rigEnvoy(t, r, "omp", "", localWriteCalls["/subscribe"]...), 1, "no_session")
	if got := r.SocketRequests("/subscribe"); len(got) != 0 {
		t.Errorf("%d writes after the refused start; want none", len(got))
	}
	if c := rigEnvoy(t, r, "omp", "", localWriteCalls["/subscribe"]...); c.exit != 0 {
		t.Fatalf("the first valid session: exit %d, %q", c.exit, c.stderr)
	}
	if got := r.SocketRequests("/subscribe"); len(got) != 1 {
		t.Errorf("%d writes; want one, under the first valid session", len(got))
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
			{"an ended turn", "turn_over", []agentsockettest.Answer{over}, 0},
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
		{"a broadcast in a message turn", []agentsockettest.Answer{envoyopstest.SocketSession(sessionA, sendGrant)}, []string{"session", "broadcast", "--message-file", "-", "--json"}, false, "BROADCAST_INCOMPLETE", commandGrantKey(t, "r-1", "d-1", "envoy.send", sessionB), 1},
		{"a send whose turn ends after the first read", []agentsockettest.Answer{assigned, over}, []string{"session", "send", sessionB, "--message-file", "-", "--json"}, false, "turn_over", "", 0},
		{"a publish whose turn ends after the first read", []agentsockettest.Answer{assigned, over}, publish, false, "turn_over", "", 0},
		{"a publish that ended", []agentsockettest.Answer{over}, publish, false, "turn_over", "", 0},
		{"a send with no credential", []agentsockettest.Answer{assigned}, []string{"session", "send", sessionB, "--message-file", "-", "--json"}, true, "NOT_SIGNED_IN", "", 0},
		{"a read with no credential", []agentsockettest.Answer{assigned}, []string{"role", "view", "example-lead", "--json"}, true, "NOT_SIGNED_IN", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "go-harness", tc.answers...)
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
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
			if sends := r.Requests("/v1/messages/send"); tc.key != "" && len(sends) == 1 {
				if body := requestBody(t, sends[0].Body); body["idempotency_key"] != tc.key || body["target_session"] != sessionB {
					t.Errorf("send body %v; want the send grant's destination %s and key %s", body, sessionB, tc.key)
				}
			} else if tc.key != "" {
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
	t.Run("an unknown outcome is sent once more with the grant's key, and the caller gets no rerun", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
		problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", "session", "send", sessionB, "--message-file", "-", "--json"), outcomeUnknown, "SERVER_REFUSED")
		sends := r.Requests("/v1/messages/send")
		if len(sends) != 2 {
			t.Fatalf("%d sends; want two, the second after a fresh session read", len(sends))
		}
		if hint, _ := problem["hint"].(string); problem["idempotency_key"] != nil || strings.Contains(hint, want) || strings.Contains(hint, "--idempotency-key") {
			t.Errorf("problem %v offers the grant's key for a rerun; want no key and no rerun (A43, T13)", problem)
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
	r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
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
	r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionC, joined))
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
		if request.Query.Get("exclude_ids") != sessionA || request.Query.Get("machine") != envoyopstest.Machine || request.Query.Has("limit") || request.Query.Has("page_token") {
			t.Errorf("list query %v; want the caller excluded, this machine, and no limit or page token", request.Query)
		}
	}
}

// Spec v96 R15 for session broadcast --dry-run, in text and --json, with no socket and on each
// socket kind: each run reads the listener once, with the send's query, lists the sessions and the
// count, and writes nothing. The variable that chose a preview with no read before v96 is set, and
// changes nothing.
func TestCommandBroadcastPreviewReadsTheListenerOnce(t *testing.T) {
	kinds := map[string]*agentsockettest.SocketKind{"no socket": nil}
	for _, kind := range agentsockettest.SocketKinds() {
		kinds[kind.Name] = &kind
	}
	for name, kind := range kinds {
		t.Run(name, func(t *testing.T) {
			r := envoyopstest.New(t)
			if kind != nil {
				r.WithSocket(t, kind.Env, kind.Session(sessionA, ""))
			} else {
				r.UnderOhMyPi(sessionA)
			}
			r.Env["ENVOY_TEST_PREVIEW_WITHOUT_READ"] = "1"
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
			text := rigEnvoy(t, r, "omp", "", "session", "broadcast", "--dry-run", "--title", "example")
			asJSON := rigEnvoy(t, r, "omp", "", "session", "broadcast", "--dry-run", "--title", "example", "--json")
			for _, c := range []call{text, asJSON} {
				if c.exit != 0 {
					t.Fatalf("exit %d, stdout %q, stderr %q", c.exit, c.stdout, c.stderr)
				}
			}
			var out map[string]json.RawMessage
			if err := json.Unmarshal([]byte(asJSON.stdout), &out); err != nil {
				t.Fatalf("--json output %q: %v", asJSON.stdout, err)
			}
			if got := slices.Sorted(maps.Keys(out)); !slices.Equal(got, []string{"items", "query", "total"}) {
				t.Errorf("--json members %q; want query, items and total", got)
			}
			var query map[string]string
			var items []listenerwire.SessionInfo
			if json.Unmarshal(out["query"], &query) != nil || json.Unmarshal(out["items"], &items) != nil || string(out["total"]) != "2" || len(items) != 2 {
				t.Errorf("--json output %q; want the query, both sessions and total 2", asJSON.stdout)
			}
			want := map[string]string{"machine": envoyopstest.Machine, "title": "example", "subagents": "false", "untitled": "false", "exclude_ids": sessionA}
			if !maps.Equal(query, want) {
				t.Errorf("--json query %v; want %v", query, want)
			}
			reads := r.Requests("/v1/sessions")
			if len(reads) != 2 || len(r.Requests("/v1/messages/send")) != 0 {
				t.Fatalf("%d session reads and %d sends; want one read for each run and no send", len(reads), len(r.Requests("/v1/messages/send")))
			}
			for _, read := range reads {
				if read.Query.Has("limit") || !maps.EqualFunc(read.Query, url.Values{"machine": {want["machine"]}, "title": {"example"}, "subagents": {"false"}, "untitled": {"false"}, "exclude_ids": {sessionA}}, slices.Equal[[]string]) {
					t.Errorf("list query %v; want %v and no limit", read.Query, want)
				}
			}
			if r.Socket != nil && len(r.Socket.Effects()) != 0 {
				t.Errorf("%d socket writes; want none", len(r.Socket.Effects()))
			}
			if !strings.Contains(text.stdout, sessionB+"\t") || !strings.Contains(text.stdout, "Would send to 2 sessions") {
				t.Errorf("text %q; want each session and the count", text.stdout)
			}
		})
	}
}

func wholeList(items ...string) listenerclienttest.Answer {
	rows := make([]listenerwire.SessionInfo, 0, len(items))
	for _, item := range items {
		rows = append(rows, listenerwire.SessionInfo{SessionID: item})
	}
	body, _ := json.Marshal(rows)
	return listenerclienttest.Answer{Body: string(body)}
}

func TestCommandAllSessions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		limited bool
	}{
		{"session list --all", []string{"session", "list", "--all", "--json"}, false},
		{"session broadcast", []string{"session", "broadcast", "--message-file", "-", "--json"}, false},
		{"session broadcast --dry-run", []string{"session", "broadcast", "--dry-run", "--json"}, false},
		{"session broadcast --dry-run --all-machines", []string{"session", "broadcast", "--dry-run", "--all-machines", "--json"}, false},
		{"session list keeps its page", []string{"session", "list", "--json"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			scriptMessages(r)
			answer := wholeList(sessionB, sessionC)
			if tc.limited {
				answer.Header = http.Header{listenerwire.SessionsTotalHeader: {"5"}}
			}
			r.Listener.Script(http.MethodGet, "/v1/sessions", answer)
			c := rigEnvoy(t, r, "omp", "hello", tc.args...)
			if c.exit != 0 {
				t.Fatalf("exit %d, %q", c.exit, c.stderr)
			}
			reads := r.Requests("/v1/sessions")
			if len(reads) != 1 {
				t.Fatalf("%d session reads; want one", len(reads))
			}
			if query := reads[0].Query; query.Has("limit") != tc.limited || query.Has("page_token") {
				t.Errorf("list query %v; want a limit only on the bounded page, and no page token", query)
			}
			if query := reads[0].Query; slices.Contains(tc.args, "--all-machines") && query.Has("machine") {
				t.Errorf("list query %v; want no machine key, since every machine is selected", query)
			}
			if tc.limited {
				var page []json.RawMessage
				if err := json.Unmarshal([]byte(c.stdout), &page); err != nil || len(page) != 2 {
					t.Errorf("output %q: %v; want the page as a bare array of two", c.stdout, err)
				}
				return
			}
			var out struct {
				Items []json.RawMessage `json:"items"`
				Total *int              `json:"total"`
				Sent  []json.RawMessage `json:"sent"`
			}
			if err := json.Unmarshal([]byte(c.stdout), &out); err != nil {
				t.Fatalf("output %q: %v", c.stdout, err)
			}
			if got := len(out.Items) + len(out.Sent); got != 2 || out.Total == nil || *out.Total != got {
				t.Errorf("output %s; want two sessions and a total equal to them", c.stdout)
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
	r.Env["ENVOY_TOKEN"] = "completion-tok"
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionA + `"},{"session_id":"` + sessionB + `"}]`})
	for name, value := range r.Env {
		t.Setenv(name, value)
	}
	for i, leaf := range []string{"send", "view"} {
		t.Run(leaf, func(t *testing.T) {
			program := newProgram(migration)
			var out bytes.Buffer
			program.Root.SetOut(&out)
			program.Run(t.Context(), []string{"__complete", "session", leaf, ""})
			if got := out.String(); !strings.Contains(got, sessionA+"\n") || !strings.Contains(got, sessionB+"\n") {
				t.Errorf("envoy __complete session %s printed %q; want both sessions", leaf, got)
			}
			requests := r.Requests("/v1/sessions")
			if len(requests) != i+1 || requests[i].Query.Get("limit") != "20" || requests[i].Header.Get("Authorization") != "Bearer completion-tok" {
				t.Errorf("completion reads %+v; want one more read with limit 20 and the literal ENVOY_TOKEN (C91)", requests)
			}
		})
	}
	if got := r.Broker.Sessions(); len(got) != 0 {
		t.Errorf("completion traded for %q", got)
	}
}

func TestCommandLocalOperationsNeedASocket(t *testing.T) {
	calls := map[string][]string{
		"topic follow":         {"topic", "follow", topic, "--json"},
		"topic unfollow":       {"topic", "unfollow", topic, "--json"},
		"topic unfollow --all": {"topic", "unfollow", "--all", "--json"},
		"topic list":           {"topic", "list", "--json"},
		"role claim":           {"role", "claim", "example-lead", "--json"},
		"inbox view":           {"inbox", "view", "--json"},
	}
	for _, place := range []struct {
		name, ancestry string
		env            map[string]string
	}{
		{"a timer", "timer", nil},
		{"a person's terminal", "terminal", nil},
		{"a detected session", "omp", map[string]string{"OMP_SESSION_ID": sessionA}},
		{"an agent session of unknown identity", "omp", map[string]string{"ENVOY_TEST_DETECTION": "unknown-identity"}},
	} {
		for name, args := range calls {
			t.Run(place.name+"/"+name, func(t *testing.T) {
				r := envoyopstest.New(t)
				maps.Copy(r.Env, place.env)
				interest := `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["` + topic + `"],"updated_at":1}`
				r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: interest})
				r.Listener.Script(http.MethodPost, "/v1/interests/unsubscribe", listenerclienttest.Answer{Body: `{"removed":["` + topic + `"]}`})
				r.Listener.Script(http.MethodGet, "/v1/interests/"+sessionA, listenerclienttest.Answer{Body: interest})
				r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":[],"updated_at":1,"holder_epoch":3}`})
				problem := expectFailure(t, rigEnvoy(t, r, place.ancestry, "", args...), 1, "NO_SOCKET")
				if detail, _ := problem["detail"].(string); !strings.Contains(detail, "ENVOY_AGENT_SOCKET") || problem["applied"] != "no" {
					t.Errorf("problem %v; want applied no and a detail that names ENVOY_AGENT_SOCKET", problem)
				}
				expectNothingSent(t, r)
			})
		}
	}
}

func TestCommandUnknownIdentity(t *testing.T) {
	identityDependent := map[string][]string{
		"session send":                {"session", "send", sessionB, "--message-file", "-", "--json"},
		"topic publish":               {"topic", "publish", topic, "--message-file", "-", "--json"},
		"session broadcast":           {"session", "broadcast", "--message-file", "-", "--json"},
		"session broadcast --dry-run": {"session", "broadcast", "--dry-run", "--json"},
		"session view --self":         {"session", "view", "--self", "--json"},
	}
	reads := map[string][]string{
		"session list":       {"session", "list", "--json"},
		"session list --all": {"session", "list", "--all", "--json"},
		"session view":       {"session", "view", sessionB, "--json"},
		"role view":          {"role", "view", "example-lead", "--json"},
	}
	rig := func(t *testing.T) *envoyopstest.Rig {
		r := envoyopstest.New(t)
		r.Env["ENVOY_TEST_DETECTION"], r.Env["AGENT_SECRETS_SESSION"] = "unknown-identity", sessionC
		scriptMessages(r)
		r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}}, Body: `[{"session_id":"` + sessionB + `"}]`})
		r.Listener.Script(http.MethodGet, "/v1/roles/example-lead", listenerclienttest.Answer{Body: `{"role":"example-lead","holder":"` + sessionB + `","holder_state":"connected","machine_id":"m","claim_revision":1}`})
		return r
	}
	refused := func(t *testing.T, c call) {
		t.Helper()
		problem := expectFailure(t, c, 1, "UNKNOWN_IDENTITY")
		if detail, _ := problem["detail"].(string); !strings.Contains(detail, "ENVOY_AGENT_SOCKET") || problem["applied"] != "no" {
			t.Errorf("problem %v; want applied no and a detail that points to ENVOY_AGENT_SOCKET", problem)
		}
	}
	t.Run("with a broker route", func(t *testing.T) {
		for name, args := range mergedCalls(identityDependent, reads) {
			t.Run(name, func(t *testing.T) {
				r := rig(t)
				refused(t, rigEnvoy(t, r, "omp", "hello", args...))
				expectNothingSent(t, r)
			})
		}
	})
	t.Run("with a bearer", func(t *testing.T) {
		for name, args := range identityDependent {
			t.Run(name, func(t *testing.T) {
				r := rig(t)
				r.Env["ENVOY_TOKEN"] = "reader-token"
				refused(t, rigEnvoy(t, r, "omp", "hello", args...))
				expectNothingSent(t, r)
			})
		}
		for name, args := range reads {
			t.Run(name, func(t *testing.T) {
				r := rig(t)
				r.Env["ENVOY_TOKEN"] = "reader-token"
				if c := rigEnvoy(t, r, "omp", "", args...); c.exit != 0 {
					t.Fatalf("exit %d, %q; want the listener's answer", c.exit, c.stderr)
				}
				if got := len(r.Listener.Requests()); got != 1 || len(r.Broker.Sessions()) != 0 {
					t.Errorf("%d listener requests and trades %q; want one read and no trade", got, r.Broker.Sessions())
				}
			})
		}
	})
	t.Run("control: the same caller with its session", func(t *testing.T) {
		r := rig(t)
		delete(r.Env, "ENVOY_TEST_DETECTION")
		r.Env["OMP_SESSION_ID"] = sessionA
		if c := send(t, r, "omp", sessionB); c.exit != 0 {
			t.Fatalf("exit %d, %q", c.exit, c.stderr)
		}
		if sent := requestBody(t, r.Requests("/v1/messages/send")[0].Body); sent["source_session"] != sessionA {
			t.Errorf("send body %v; want source_session %s", sent, sessionA)
		}
	})
}

func mergedCalls(groups ...map[string][]string) map[string][]string {
	all := map[string][]string{}
	for _, group := range groups {
		maps.Copy(all, group)
	}
	return all
}

func TestCommandBroadcastUnknownStepIsRecoveredBySessionSend(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
	r.Listener.Script(http.MethodPost, "/v1/messages/send",
		listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`},
		listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	keyC := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionC)).String()
	recovery := "envoy session send " + sessionC + " --idempotency-key " + keyC
	broadcast := []string{"session", "broadcast", "--message-file", "-", "--invocation-id", invocation}
	problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", append(broadcast, "--json")...), outcomeUnknown, "BROADCAST_INCOMPLETE")
	steps, _ := json.Marshal(problem["steps"])
	if want := `{"applied":"unknown","key":"` + keyC + `","step":"` + sessionC + `"}`; !strings.Contains(string(steps), want) {
		t.Errorf("steps %s; want %s", steps, want)
	}
	if hint, _ := problem["hint"].(string); !strings.Contains(hint, recovery) {
		t.Errorf("hint %q does not name %q", hint, recovery)
	}
	text := rigEnvoy(t, r, "omp", "hello", broadcast...)
	if text.exit != outcomeUnknown || text.stdout != "" || !strings.Contains(text.stderr, "Step "+sessionC+": applied unknown (key "+keyC+")\n") || !strings.Contains(text.stderr, recovery) {
		t.Errorf("text: exit %d, stdout %q, stderr %q; want exit %d, the step's key and %q", text.exit, text.stdout, text.stderr, outcomeUnknown, recovery)
	}
	sends := r.Requests("/v1/messages/send")
	var lastToC []byte
	for _, request := range sends {
		if requestBody(t, request.Body)["target_session"] == sessionC {
			lastToC = request.Body
		}
	}
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-2","recipient":"` + sessionC + `","state":"connected"}`})
	if c := rigEnvoy(t, r, "omp", "hello", "session", "send", sessionC, "--message-file", "-", "--idempotency-key", keyC, "--json"); c.exit != 0 {
		t.Fatalf("the recovering send: exit %d, %q", c.exit, c.stderr)
	}
	after := r.Requests("/v1/messages/send")
	if len(after) != len(sends)+1 {
		t.Fatalf("the recovering send made %d requests; want one", len(after)-len(sends))
	}
	recovered, _ := json.Marshal(requestBody(t, after[len(sends)].Body))
	original, _ := json.Marshal(requestBody(t, lastToC))
	if string(recovered) != string(original) {
		t.Errorf("the recovering send's body %s differs from the broadcast's write %s; the listener keeps one key only for the same inputs", recovered, original)
	}
	before := len(r.Listener.Requests())
	old := rigEnvoy(t, r, "omp", "hello", append(broadcast, "--idempotency-key", keyC)...)
	if old.exit != 2 || old.stdout != "" || !strings.Contains(old.stderr, "idempotency-key") || len(r.Listener.Requests()) != before {
		t.Errorf("broadcast --idempotency-key: exit %d, stdout %q, stderr %q, %d new requests; want exit 2 before any request", old.exit, old.stdout, old.stderr, len(r.Listener.Requests())-before)
	}
}

func socketVerdict(t *testing.T, answer agentsockettest.Answer) *agentsocket.Error {
	t.Helper()
	s := agentsockettest.New(t)
	s.Script(http.MethodGet, "/session", answer)
	_, err := agentsocket.New(agentsocket.Options{Path: s.Path, Timeout: envoyopstest.SocketBound}).Session(t.Context())
	var refusal *agentsocket.Error
	if !errors.As(err, &refusal) {
		t.Fatalf("agentsocket read %d %s as %v; want a refusal", answer.Status, answer.Body, err)
	}
	t.Logf("agentsocket reads %d %s as %s with retryable %t", answer.Status, answer.Body, refusal.Code, refusal.Retryable)
	return refusal
}

func TestCommandSocketRefusesTheSession(t *testing.T) {
	for _, tc := range []struct {
		code, reason string
		status       int
	}{
		{"refused", "Envoy refuses the address subagent~QQ~task", http.StatusForbidden},
		{"not_connected", "Envoy does not answer", http.StatusServiceUnavailable},
	} {
		answer := agentsockettest.Answer{Status: tc.status, Body: `{"code":"` + tc.code + `","error":"` + tc.reason + `"}`}
		verdict := socketVerdict(t, answer)
		if tc.code == "refused" && verdict.Retryable {
			t.Errorf("agentsocket marks a 403 refused retryable; a second try cannot help")
		}
		for name, args := range map[string][]string{
			"session send":        {"session", "send", sessionB, "--message-file", "-", "--json"},
			"topic publish":       {"topic", "publish", topic, "--message-file", "-", "--json"},
			"topic follow":        {"topic", "follow", topic, "--json"},
			"session view --self": {"session", "view", "--self", "--json"},
		} {
			t.Run(tc.code+"/"+name, func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, "", answer)
				scriptMessages(r)
				r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + topic + `"],"already":[],"refused":[],"warnings":[]}`})
				problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", args...), 1, tc.code)
				if detail, _ := problem["detail"].(string); !strings.Contains(detail, tc.reason) || problem["status"] != float64(tc.status) || problem["applied"] != "no" {
					t.Errorf("problem %v; want status %d, applied no and Envoy's reason %q", problem, tc.status, tc.reason)
				}
				if retryable, given := problem["retryable"].(bool); !given || retryable != verdict.Retryable {
					t.Errorf("problem %v; want retryable %t, as agentsocket decides for this answer", problem, verdict.Retryable)
				}
				expectNothingSent(t, r)
				if got := r.SocketRequests("/subscribe"); len(got) != 0 {
					t.Errorf("%d subscribe writes; want none", len(got))
				}
			})
		}
	}
}

func TestCommandSubscribeRefusedAsInvalid(t *testing.T) {
	for _, refused := range []string{"notifications.role.example-lead", "notifications.agent." + sessionB} {
		t.Run(refused, func(t *testing.T) {
			reason := refused + " is not a topic this session may follow: its mail goes to the role's holder or that agent only"
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Status: http.StatusBadRequest, Body: `{"code":"invalid","error":"` + reason + `"}`})
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "", "topic", "follow", refused, "--json"), 1, "invalid")
			if problem["detail"] != reason || problem["status"] != float64(http.StatusBadRequest) || problem["applied"] != "no" {
				t.Errorf("problem %v; want the socket's refusal %q as it came, status 400 and applied no", problem, reason)
			}
			text := rigEnvoy(t, r, "omp", "", "topic", "follow", refused)
			if text.exit != 1 || text.stdout != "" || !strings.HasPrefix(text.stderr, "invalid: "+reason+"\n") {
				t.Errorf("text: exit %d, stdout %q, stderr %q; want exit 1 and the socket's refusal", text.exit, text.stdout, text.stderr)
			}
			if got := r.SocketRequests("/subscribe"); len(got) != 2 {
				t.Errorf("%d subscribe writes; want one for each call", len(got))
			}
			expectNothingSent(t, r)
		})
	}
}

func TestCommandRoleClaimRefusedByTheSocket(t *testing.T) {
	for _, refusal := range agentsockettest.RoleRefusals() {
		t.Run(refusal.Name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, "/role", refusal.Answer)
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "", "role", "claim", agentsockettest.RefusedRole, "--json"), 1, refusal.Code)
			if problem["detail"] != refusal.Detail || problem["status"] != float64(refusal.Status) || problem["applied"] != "no" {
				t.Errorf("problem %v; want Envoy's text %q as it came, status %d and applied no", problem, refusal.Detail, refusal.Status)
			}
			if retryable, given := problem["retryable"].(bool); !given || retryable != refusal.Retryable {
				t.Errorf("problem %v; want retryable %t", problem, refusal.Retryable)
			}
			text := rigEnvoy(t, r, "omp", "", "role", "claim", agentsockettest.RefusedRole)
			if text.exit != 1 || text.stdout != "" || !strings.HasPrefix(text.stderr, refusal.Code+": "+refusal.Detail+"\n") {
				t.Errorf("text: exit %d, stdout %q, stderr %q; want exit 1 and the socket's error", text.exit, text.stdout, text.stderr)
			}
			if got := r.SocketRequests("/role"); len(got) != 2 {
				t.Errorf("%d role writes; want one for each call", len(got))
			}
			expectNothingSent(t, r)
		})
	}
}

var scenarioVariables = []string{
	"PATH", "HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
	"ENVOY_URL", "ENVOY_TOKEN", "ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND", "ENVOY_MACHINE_ID", "ENVOY_TEST_ANCESTRY",
	"ENVOY_TEST_SOCKET_TIMEOUT", "ENVOY_TEST_DETECTION", "ENVOY_TEST_LISTENER_REFUSED_DIALS", "ENVOY_TEST_DIAL_LOG", "OMP_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "DISPATCH_SESSION_ID", "AGENT_SECRETS_SESSION",
	"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_URL", "CODEX_THREAD_ID", "ENVOY_CONFIG_FILE",
	"ENVOY_NATS_URL", "ENVOY_TOKEN_FILE", "http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY",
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
