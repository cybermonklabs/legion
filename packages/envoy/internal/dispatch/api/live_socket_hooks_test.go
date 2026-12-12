//go:build testhooks

package api

import (
	"net/http"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A test hook closes every open socket, a person's and a bearer's, with its code, and the page's
// reconnect is served.
func requireTheHookClosesEverySocket(t *testing.T, hook string, code int, reason string) {
	t.Helper()
	rig := newLiveSocketRig(t, testServerOptions{testHooks: true}, nil)
	person := rig.dialBuild(t, "dev", asUser("alice"))
	agent := rig.dial(t, withBearer("agent-token"))
	rig.sockets(t, 2)

	if response := dispatchRequest(t, rig.handler, http.MethodPost, hook, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("POST %s: status=%d body=%s", hook, response.Code, response.Body.String())
	}
	for name, client := range map[string]*socketClient{"the person's": person, "the agent's": agent} {
		if closed := client.closeError(t); closed.Code != code || closed.Text != reason {
			t.Errorf("%s socket closed with %d %q, want %d %q", name, closed.Code, closed.Text, code, reason)
		}
	}

	again := rig.dialBuild(t, "dev", asUser("alice"))
	again.send(t, LiveUnsubscribe{Type: "unsubscribe"})
	again.refusal(t, "", "INVALID_FRAME")
}

func TestTheRotateHookClosesEverySocketWithMaxAge(t *testing.T) {
	t.Parallel()
	requireTheHookClosesEverySocket(t, "/api/v1/live/_test/rotate", contracts.LiveSocketMaxAgeClose, "max age")
}

func TestTheDisconnectHookClosesEverySocketWithServiceRestart(t *testing.T) {
	t.Parallel()
	requireTheHookClosesEverySocket(t, "/api/v1/live/_test/disconnect", gws.CloseServiceRestart, "")
}
