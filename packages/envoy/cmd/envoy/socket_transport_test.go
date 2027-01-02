package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

var socketSessionCommands = map[string][]string{
	"topic follow": {"topic", "follow", topic, "--json"},
	"session send": {"session", "send", sessionB, "--message-file", "-", "--json"},
}

func socketRig(t *testing.T, session agentsockettest.Answer) *envoyopstest.Rig {
	t.Helper()
	r := envoyopstest.New(t).WithSocket(t, "", session)
	r.Env["OMP_SESSION_ID"] = sessionC
	scriptMessages(r)
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + topic + `"],"already":[],"refused":[],"warnings":[]}`})
	return r
}

// Spec R7 and c-socket part (3): a successful GET /session whose session is not a UUID gives
// INVALID_SOCKET_SESSION, exit 1, with a UUID OMP_SESSION_ID set: one session read, no socket
// write, no listener request and no trade. The socket's own invalid refusal keeps its code.
func TestCommandSocketSessionThatIsNotAUUID(t *testing.T) {
	for _, session := range []string{"", "  ", "with space", "bad-session"} {
		for name, args := range socketSessionCommands {
			t.Run(name+"/"+session, func(t *testing.T) {
				r := socketRig(t, envoyopstest.SocketSession(session, ""))
				problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", args...), 1, "INVALID_SOCKET_SESSION")
				if problem["applied"] != "no" {
					t.Errorf("problem %v; want applied no", problem)
				}
				if reads, writes := len(r.SocketRequests("/session")), len(r.SocketRequests("/subscribe")); reads != 1 || writes != 0 {
					t.Errorf("%d session reads and %d writes at the socket; want one read and no write", reads, writes)
				}
				expectNothingSent(t, r)
			})
		}
	}
	for name, args := range socketSessionCommands {
		t.Run(name+"/the socket's invalid refusal", func(t *testing.T) {
			r := socketRig(t, agentsockettest.Answer{Status: http.StatusBadRequest, Body: `{"code":"invalid","error":"the socket refuses this read"}`})
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", args...), 1, "invalid")
			if problem["status"] != float64(http.StatusBadRequest) {
				t.Errorf("problem %v; want the socket's status 400", problem)
			}
			expectNothingSent(t, r)
		})
		t.Run(name+"/a UUID session", func(t *testing.T) {
			r := socketRig(t, envoyopstest.SocketSession(sessionA, ""))
			if c := rigEnvoy(t, r, "omp", "hello", args...); c.exit != 0 {
				t.Fatalf("exit %d, stderr %q; want the call done under session A", c.exit, c.stderr)
			}
			if got := len(r.SocketRequests("/subscribe")) + len(r.Requests("/v1/messages/send")); got != 1 {
				t.Errorf("%d writes; want one", got)
			}
		})
	}
}

// Spec R7, R9, R10 and c-socket part (3): a one-shot command reads GET /session again before its
// write. When only that second read answers a session that is not a UUID, the command exits 1 with
// INVALID_SOCKET_SESSION, applied no, and nothing goes to the listener. The control: reads that
// name the same session let the write go once, after three reads: the pin, the read that allows
// the trade (c-socket part (3)) and the read at the write after the trade (B01, B30).
func TestCommandPreWriteSessionThatIsNotAUUID(t *testing.T) {
	for name, tc := range map[string]struct {
		args  []string
		route string
	}{
		"session send":  {[]string{"session", "send", sessionB, "--message-file", "-", "--json"}, "/v1/messages/send"},
		"topic publish": {[]string{"topic", "publish", topic, "--message-file", "-", "--json"}, "/v1/messages/publish"},
	} {
		t.Run(name, func(t *testing.T) {
			r := socketRig(t, envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodGet, "/session", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession("bad-session", ""))
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", tc.args...), 1, "INVALID_SOCKET_SESSION")
			if problem["applied"] != "no" {
				t.Errorf("problem %v; want applied no", problem)
			}
			if reads, sent := len(r.SocketRequests("/session")), len(r.Listener.Requests()); reads != 2 || sent != 0 {
				t.Errorf("%d session reads and %d listener requests; want the two reads and nothing sent", reads, sent)
			}
		})
		t.Run(name+"/the control, a second read that names the same session", func(t *testing.T) {
			r := socketRig(t, envoyopstest.SocketSession(sessionA, ""))
			if c := rigEnvoy(t, r, "omp", "hello", tc.args...); c.exit != 0 {
				t.Fatalf("exit %d, stderr %q; want the write done under session A", c.exit, c.stderr)
			}
			if reads, sent := len(r.SocketRequests("/session")), len(r.Requests(tc.route)); reads != 3 || sent != 1 {
				t.Errorf("%d session reads and %d writes to %s; want three reads (the pin, the read before the trade, the read at the write) and one write", reads, sent, tc.route)
			}
		})
	}
}

var commandAgent = regexp.MustCompile(`^envoy/[^ ()]+ \((.+)\)$`)

// c-requests part (3): each request of the command to the socket names the program, its version
// and the command path, on each of the five socket routes, as the command's listener requests do.
func TestCommandSocketRequestsNameTheCommand(t *testing.T) {
	for path, args := range map[string][]string{
		"topic follow":   {"topic", "follow", topic, "--json"},
		"topic unfollow": {"topic", "unfollow", topic, "--json"},
		"role claim":     {"role", "claim", "example-lead", "--json"},
		"inbox view":     {"inbox", "view", "--json"},
		"topic list":     {"topic", "list", "--json"},
		"session send":   {"session", "send", sessionB, "--message-file", "-", "--json"},
	} {
		t.Run(path, func(t *testing.T) {
			r := socketRig(t, envoyopstest.SocketSession(sessionA, ""))
			for _, route := range []string{"/unsubscribe", "/role"} {
				r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{"removed":[],"kept":[],"role":"example-lead","warnings":[]}`})
			}
			r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
			if c := rigEnvoy(t, r, "omp", "hello", args...); c.exit != 0 {
				t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
			}
			requests := r.Socket.Requests()
			if len(requests) == 0 {
				t.Fatal("no socket request; this case cannot show the socket's User-Agent")
			}
			agents := map[string]bool{}
			for _, request := range requests {
				agent := request.Header.Get("User-Agent")
				if m := commandAgent.FindStringSubmatch(agent); m == nil || m[1] != path {
					t.Errorf("socket %s %s User-Agent %q; want envoy/VERSION (%s)", request.Method, request.Path, agent, path)
				}
				agents[agent] = true
			}
			for _, request := range r.Listener.Requests() {
				if agent := request.Header.Get("User-Agent"); !agents[agent] || len(agents) != 1 {
					t.Errorf("listener %s %s User-Agent %q; want the socket's one User-Agent %v", request.Method, request.Path, agent, agents)
				}
			}
		})
	}
}

// Spec R13 and c-writes part (5): a 429 whose body is cut is still that refusal, on the socket and
// on the listener: one request, nothing stored, exit 1 with the refusal's status and code, and
// no unknown outcome. The control: a socket write whose 2xx body is cut exits 75.
func TestCommandRefusalWithACutBody(t *testing.T) {
	follow := []string{"topic", "follow", topic, "--json"}
	for _, tc := range []struct {
		name   string
		answer agentsockettest.Answer
		exit   int
		code   string
		status any
	}{
		{"a 429 from the socket", agentsockettest.Answer{Status: http.StatusTooManyRequests, Body: `{"code":"rate_limited","error":"slow down"}`, Cut: true}, 1, "rate_limited", float64(http.StatusTooManyRequests)},
		{"the control, a 2xx from the socket", agentsockettest.Answer{Body: `{"added":["` + topic + `"]}`, Cut: true}, outcomeUnknown, "OUTCOME_UNKNOWN", float64(http.StatusOK)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := socketRig(t, envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, "/subscribe", tc.answer)
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "", follow...), tc.exit, tc.code)
			if problem["status"] != tc.status {
				t.Errorf("problem %v; want status %v", problem, tc.status)
			}
			wantEffects := 0
			if tc.exit == outcomeUnknown {
				wantEffects = 1
			}
			if writes, effects := len(r.SocketRequests("/subscribe")), len(r.Socket.Effects()); writes != 1 || effects != wantEffects || r.Socket.Dials() != 2 {
				t.Errorf("%d writes, %d effects on %d connections; want one write and %d effects on two connections, the pin's and the write's (B02)", writes, effects, r.Socket.Dials(), wantEffects)
			}
			expectNothingSent(t, r)
		})
	}
	t.Run("a 429 from the listener", func(t *testing.T) {
		var requests atomic.Int32
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			requests.Add(1)
			body := `{"code":"RATE_LI`
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+1))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(listener.Close)
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Env["ENVOY_URL"] = listener.URL
		problem := expectFailure(t, send(t, r, "omp", sessionB), 1, "RATE_LIMITED")
		if problem["status"] != float64(http.StatusTooManyRequests) || problem["applied"] != "no" {
			t.Errorf("problem %v; want status 429 and applied no", problem)
		}
		if got := requests.Load(); got != 1 {
			t.Errorf("%d listener requests; want one", got)
		}
	})
}
