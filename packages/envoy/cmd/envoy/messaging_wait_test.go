package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

func expectTheWholeWait(t *testing.T, c call) {
	t.Helper()
	problem := expectFailure(t, c, 1, "not_connected")
	if problem["applied"] != "no" || problem["retryable"] != true {
		t.Errorf("problem %v; want applied no and retryable", problem)
	}
	if c.took < envoyopstest.SocketBound {
		t.Errorf("envoy gave up after %v, before the %v wait for the socket ended", c.took, envoyopstest.SocketBound)
	}
}

func TestCommandSocketThatRefusesEveryDial(t *testing.T) {
	t.Parallel()
	send := []string{"session", "send", sessionB, "--message-file", "-", "--json"}
	t.Run("a socket file nothing listens on", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		r.Env["ENVOY_AGENT_SOCKET"] = agentsockettest.RefusedPath(t)
		scriptMessages(r)
		expectTheWholeWait(t, rigEnvoy(t, r, "omp", "hello", send...))
		expectNothingSent(t, r)
	})
	t.Run("a socket that closes every connection", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t).WithServer(agentsockettest.NewRefusedDialsCase(t, "/subscribe", -1), "")
		scriptMessages(r)
		expectTheWholeWait(t, rigEnvoy(t, r, "omp", "hello", send...))
		expectNothingSent(t, r)
		if dials, requests := r.Socket.Dials(), len(r.Socket.Requests()); dials <= 2 || requests != 0 {
			t.Errorf("%d dials and %d requests at the socket; want a dial every 50 ms and no request", dials, requests)
		}
	})
}

// A local operation waits the whole socket bound for a socket that refuses its dials: a write
// whose every dial is refused, and an inbox read whose first connection read the session and lost
// the read while every later dial is refused. Each local operation reads the session on the
// connection it writes on, so a write has no session read before a refused dial.
func TestCommandLocalOperationWaitsForASocketThatRefusesDials(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{}`})
			r.Socket.RefuseDials(func(int) bool { return true })
			expectTheWholeWait(t, rigEnvoy(t, r, "omp", "", localWriteCalls[route]...))
			expectNothingSent(t, r)
			if dials := r.Socket.Dials(); dials <= 2 {
				t.Errorf("%d refused dials; want a dial every 50 ms until the wait ended", dials)
			}
			if requests, effects := len(r.Socket.Requests()), len(r.Socket.Effects()); requests != 0 || effects != 0 {
				t.Errorf("%d requests and %d stored effects at the socket; want none", requests, effects)
			}
		})
	}
	t.Run("/inbox", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
		r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{"messages":[]}`})
		r.Socket.RefuseDials(func(dial int) bool { return dial > 1 })
		expectTheWholeWait(t, rigEnvoy(t, r, "omp", "", "inbox", "view", "--json"))
		expectNothingSent(t, r)
		if refused := r.Socket.Dials() - 1; refused <= 2 {
			t.Errorf("%d refused dials after the lost read; want a dial every 50 ms until the wait ended", refused)
		}
		if reads := len(r.SocketRequests("/inbox")); reads != 1 {
			t.Errorf("%d inbox reads; want only the lost one", reads)
		}
	})
}

func TestCommandGrantKeyedSendWhoseAnswerIsLostIsSentOnceMore(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	key := agentsocket.GrantIdempotencyKey(agentsocket.ReplyGrant{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Destination: g.Destination})
	r := envoyopstest.New(t).WithServer(g.Server, "go-harness")
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Receipt: true})
	args := []string{"session", "send", g.Destination, "--message-file", "-", "--json"}
	expectFailure(t, rigEnvoy(t, r, "omp", "hello", args...), 1, "turn_over")
	expectNothingSent(t, r)
	c := rigEnvoy(t, r, "omp", "hello", args...)
	if c.exit != 0 {
		t.Fatalf("exit %d, stderr %q; want the second attempt's receipt", c.exit, c.stderr)
	}
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 2 {
		t.Fatalf("%d POSTs to /v1/messages/send; want two, the lost one and one more", len(sends))
	}
	for i, request := range sends {
		if sent := requestBody(t, request.Body); sent["idempotency_key"] != key || sent["target_session"] != g.Destination {
			t.Errorf("attempt %d body %v; want the grant's key %s to %s", i+1, sent, key, g.Destination)
		}
	}
	if effects := r.Listener.Effects("/v1/messages/send"); len(effects) != 1 {
		t.Errorf("%d messages stored at the listener; want one", len(effects))
	}
	var receipt listenerwire.SendResponse
	if err := json.Unmarshal([]byte(c.stdout), &receipt); err != nil || receipt.DedupeKey != contracts.AgentSendDedupeKey(g.Destination, key) || !receipt.Duplicate {
		t.Errorf("stdout %q (%v); want the listener's receipt of the stored message under the grant's key %s", c.stdout, err, key)
	}
}
