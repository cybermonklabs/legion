package main

import (
	"net/http"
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
