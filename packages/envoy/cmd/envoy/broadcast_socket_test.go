package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

// Spec R7, R9 and c-socket part (3) for session broadcast, on each socket kind: the GET /session
// that the broadcast reads before a recipient's write names a session that is not a UUID. That
// step is INVALID_SOCKET_SESSION, applied no, and nothing goes to the listener. The control: a
// read that names the same session lets the write go once.
func TestCommandBroadcastPreWriteSessionThatIsNotAUUID(t *testing.T) {
	for _, kind := range agentsockettest.SocketKinds() {
		t.Run(kind.Name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, kind.Env, kind.Session(sessionA, ""), kind.Session("bad-session", ""))
			r.Env["OMP_SESSION_ID"] = sessionC
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB))
			problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", "session", "broadcast", "--message-file", "-", "--json"), 1, "BROADCAST_INCOMPLETE")
			if detail, _ := problem["detail"].(string); !strings.Contains(detail, sessionB+": failed (INVALID_SOCKET_SESSION)") {
				t.Errorf("problem %v; want the step of %s refused with INVALID_SOCKET_SESSION", problem, sessionB)
			}
			steps, _ := problem["steps"].([]any)
			if step, _ := firstStep(steps); len(steps) != 1 || step["step"] != sessionB || step["applied"] != "no" {
				t.Errorf("steps %v; want the one step of %s, applied no", steps, sessionB)
			}
			if reads, sent := len(r.SocketRequests("/session")), len(r.Requests("/v1/messages/send")); reads != 2 || sent != 0 {
				t.Errorf("%d session reads and %d sends; want the two reads and nothing sent", reads, sent)
			}
		})
		t.Run(kind.Name+"/the control, a read that names the same session", func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, kind.Env, kind.Session(sessionA, ""))
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB))
			if c := rigEnvoy(t, r, "omp", "hello", "session", "broadcast", "--message-file", "-", "--json"); c.exit != 0 {
				t.Fatalf("exit %d, stderr %q; want the broadcast sent under session A", c.exit, c.stderr)
			}
			if targets := sentTargets(t, r); len(targets) != 1 || targets[0] != sessionB {
				t.Errorf("sends to %q; want one to %s", targets, sessionB)
			}
		})
	}
}

func firstStep(steps []any) (map[string]any, bool) {
	if len(steps) == 0 {
		return nil, false
	}
	step, ok := steps[0].(map[string]any)
	return step, ok
}
