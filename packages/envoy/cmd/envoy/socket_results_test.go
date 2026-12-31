package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

// socketLeaves are the calls whose result comes from the socket alone (spec v96 R17 rows P1, P2
// and P4, and the other local operations).
var socketLeaves = map[string][]string{
	"topic follow":         {"topic", "follow", topic},
	"topic unfollow":       {"topic", "unfollow", topic},
	"topic unfollow --all": {"topic", "unfollow", "--all"},
	"topic list":           {"topic", "list"},
	"role claim":           {"role", "claim", "example-lead"},
	"inbox view":           {"inbox", "view"},
	"session view --self":  {"session", "view", "--self"},
}

// hasMember reports whether the JSON value holds name as a member at any depth.
func hasMember(value any, name string) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, member := range v {
			if key == name || hasMember(member, name) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if hasMember(item, name) {
				return true
			}
		}
	}
	return false
}

// Spec v96 R42 on each socket kind: a result that comes from the socket has no updated_at member,
// because the socket's answers have none, and no call reads the listener for it. The listener
// serves the session's interest record with updated_at, so a call that read it would show both a
// listener request and the member.
func TestSocketResultsHaveNoUpdatedAtAndReadNoListener(t *testing.T) {
	for _, kind := range agentsockettest.SocketKinds() {
		for name, args := range socketLeaves {
			t.Run(kind.Name+"/"+name, func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, kind.Env, kind.Session(sessionA, `,"role":"example-helper"`))
				r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + topic + `"],"already":[],"refused":[],"warnings":[]}`})
				r.Socket.Script(http.MethodPost, "/unsubscribe", agentsockettest.Answer{Body: `{"removed":["` + topic + `"],"kept":[]}`})
				r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"example-lead","released":"example-helper","warnings":[]}`})
				r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
				interest := `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["` + topic + `"],"updated_at":1767225600000}`
				r.Listener.Script(http.MethodGet, "/v1/interests/"+sessionA, listenerclienttest.Answer{Body: interest})
				r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[` + interest + `]`})
				for _, mode := range [][]string{{"--json"}, nil} {
					c := rigEnvoy(t, r, "omp", "", append(append([]string{}, args...), mode...)...)
					if c.exit != 0 {
						t.Fatalf("%v: exit %d, stderr %q; want the socket's result", mode, c.exit, c.stderr)
					}
					if strings.Contains(c.stdout, "updated_at") || strings.Contains(c.stdout, "1767225600000") {
						t.Errorf("%v: stdout %q names updated_at or the listener's time", mode, c.stdout)
					}
					if mode == nil {
						continue
					}
					var value any
					if err := json.Unmarshal([]byte(c.stdout), &value); err != nil {
						t.Fatalf("stdout %q is no JSON: %v", c.stdout, err)
					}
					if hasMember(value, "updated_at") {
						t.Errorf("result %s has an updated_at member", c.stdout)
					}
				}
				expectNothingSent(t, r)
				if reads := len(r.SocketRequests("/session")); reads != 2 {
					t.Errorf("%d socket session reads for two calls; want one each", reads)
				}
			})
		}
	}
}
