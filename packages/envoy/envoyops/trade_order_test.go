package envoyops_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

// c-socket part (3): a write whose GET /session read before the write fails, or names another
// session, ends with no broker trade and no listener request, on each socket kind. The first read
// (the operation's startup) names A; the read before the write answers the case. The control: the
// same write whose read before the write names A again trades once, for A.
func TestAWriteWhoseReadBeforeTheWriteFailsTradesNothing(t *testing.T) {
	t.Parallel()
	kinds := agentsockettest.SocketKinds()
	if len(kinds) == 0 {
		t.Fatal("UNKNOWN: no socket kind to run on")
	}
	offline := agentsockettest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"not_connected","error":"Envoy does not answer"}`}
	refused := agentsockettest.Answer{Status: http.StatusForbidden, Body: `{"code":"refused","error":"the alias registration failed"}`}
	for _, kind := range kinds {
		for _, tc := range []struct {
			name   string
			second func() agentsockettest.Answer
			code   string
		}{
			{"not_connected", func() agentsockettest.Answer { return offline }, "not_connected"},
			{"refused", func() agentsockettest.Answer { return refused }, "refused"},
			{"another session", func() agentsockettest.Answer { return kind.Session(sessionB, "") }, "SESSION_CHANGED"},
		} {
			for _, write := range []string{"send", "publish"} {
				t.Run(kind.Name+"/"+tc.name+"/"+write, func(t *testing.T) {
					t.Parallel()
					r := envoyopstest.New(t).WithSocket(t, kind.Env, kind.Session(sessionA, ""), tc.second())
					scriptSends(r)
					ops := open(t, r)
					var err error
					if write == "send" {
						_, err = ops.Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: message("hello")})
					} else {
						_, err = ops.Publish(t.Context(), envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello")})
					}
					if code(err) != tc.code {
						t.Fatalf("%s: error %v (code %q); want %s", write, err, code(err), tc.code)
					}
					wantNoTrade(t, r)
					if got := len(r.Listener.Requests()); got != 0 {
						t.Errorf("%d listener requests; want none", got)
					}
				})
			}
		}
		t.Run(kind.Name+"/control", func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t).WithSocket(t, kind.Env, kind.Session(sessionA, ""))
			scriptSends(r)
			if _, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: message("hello")}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			wantTradesFor(t, r, sessionA)
		})
	}
}
