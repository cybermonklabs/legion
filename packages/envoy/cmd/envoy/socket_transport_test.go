package main

import (
	"net/http"
	"regexp"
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
