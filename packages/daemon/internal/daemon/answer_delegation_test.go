package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// Exercise the factories the running answer loop receives, along with its non-delegated Envoy
// fallback. The Dispatch and Envoy fixtures record requests on separate origins.
func TestAnswerDelegationScopesAndRenewsSessionWrites(t *testing.T) {
	for _, tc := range []struct {
		name        string
		brokerEnvoy bool
	}{
		{"broker listener", true},
		{"listener token file", false},
	} {
		t.Run(tc.name, func(t *testing.T) { testAnswerDelegationRoutes(t, tc.brokerEnvoy) })
	}
}

func testAnswerDelegationRoutes(t *testing.T, brokerEnvoy bool) {
	t.Helper()
	upstream := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
	listener := newCredentialListener(t)
	cfg := listenerBrokerConfig(listener.URL)
	cfg.DispatchURL, cfg.DispatchTokenBroker = upstream.URL, true
	const bearer = "fixture-envoy-bearer"
	var envoyToken string
	if !brokerEnvoy {
		cfg.EnvoyTokenFile = writeSecret(t, "envoy-token", bearer)
		envoyToken = bearer
	}
	cfg.Answers = &config.Answers{}
	var trades atomic.Int64
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAnswerTrade(t, r) {
			status, token := mintsTheDaemonsToken(0)
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(token)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("session-token-%s-%d", r.Form.Get("subject_token"), trades.Add(1)),
			"token_type":   "DPoP", "expires_in": 900, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	}))
	defer broker.Close()
	creds, err := settleCredentials(t.Context(), cfg, envoyToken, "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.URL)), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	loop := answerFactoryFixture(cfg, creds)
	if loop.ReplyDispatch == nil || (loop.ReplyEnvoy != nil) != brokerEnvoy {
		t.Fatalf("reply factories: Dispatch configured = %t, Envoy configured = %t; want Dispatch and Envoy = %t",
			loop.ReplyDispatch != nil, loop.ReplyEnvoy != nil, brokerEnvoy)
	}
	for _, tc := range []struct{ route, path, session, want string }{
		{"comment", "/api/v1/comments/comment-id/reply", "ses_a", "session-token-ses_a-1"},
		{"message", "/api/v1/messages/message-id/reply", "ses_a", "session-token-ses_a-1"},
		{"ask", "/api/v1/issues/EXAMPLE-1/comments", "ses_a", "session-token-ses_a-1"},
		{"thread", "/api/v1/issues/EXAMPLE-1/comments", "ses_a", "session-token-ses_a-1"},
		{"envoy", "/v1/messages/send", "ses_a", "session-token-ses_a-1"},
		{"message", "/api/v1/messages/message-id/reply", "ses_b", "session-token-ses_b-2"},
		{"after expiry", "/api/v1/messages/message-id/reply", "ses_a", "session-token-ses_a-3"},
	} {
		if tc.route == "after expiry" {
			// Replace the retained record with an expired copy, without racing a timer or sleeping.
			held := creds.answers.held(tc.session)
			if held == nil {
				t.Fatal("no cached token to expire")
			}
			creds.answers.cached.Store(tc.session, &answerDelegation{access: held.access, expires: time.Unix(1, 0)})
		}
		t.Run(tc.route+"/"+tc.session, func(t *testing.T) {
			client := loop.ReplyDispatch(tc.session)
			beforeDispatch, beforeEnvoy := len(upstream.received()), len(listener.received())
			var err error
			ctx := t.Context()
			switch tc.route {
			case "comment":
				err = client.ReplyToComment(ctx, "comment-id", "EXAMPLE-1", 1, tc.session, "answer")
			case "ask":
				err = client.ReplyOnAsk(ctx, "EXAMPLE-1", "ask-id", tc.session, "answer")
			case "thread":
				err = client.ReplyInThread(ctx, "EXAMPLE-1", "comment-id", tc.session, "answer")
			case "envoy":
				sender := loop.Envoy
				if loop.ReplyEnvoy != nil {
					sender = loop.ReplyEnvoy(tc.session)
				}
				err = sender.Send(ctx, notify.Message{Target: "ses_asker", SourceSession: tc.session, Text: "answer"})
			default:
				err = client.ReplyToMessage(ctx, "message-id", 1, tc.session, "answer")
			}
			if err != nil {
				t.Fatal(err)
			}
			dispatchRequests, envoyRequests := upstream.received(), listener.received()
			if tc.route == "envoy" {
				if len(dispatchRequests) != beforeDispatch || len(envoyRequests) != beforeEnvoy+1 {
					t.Fatalf("Envoy reply reached the wrong origin: Dispatch=%d, Envoy=%d new requests", len(dispatchRequests)-beforeDispatch, len(envoyRequests)-beforeEnvoy)
				}
				got := envoyRequests[beforeEnvoy]
				if got.method != http.MethodPost || got.path != tc.path {
					t.Fatalf("Envoy request = %s %s, want POST %s", got.method, got.path, tc.path)
				}
				if brokerEnvoy {
					requireDPoP(t, listener.URL, got, tc.want)
				} else if got.header.Get("Authorization") != "Bearer "+bearer || got.header.Get("DPoP") != "" {
					t.Fatal("Envoy token file must retain the bearer path")
				}
				return
			}
			if len(dispatchRequests) != beforeDispatch+1 || len(envoyRequests) != beforeEnvoy {
				t.Fatalf("Dispatch reply reached the wrong origin: Dispatch=%d, Envoy=%d new requests", len(dispatchRequests)-beforeDispatch, len(envoyRequests)-beforeEnvoy)
			}
			got := dispatchRequests[beforeDispatch]
			if got.method != http.MethodPost || got.target != tc.path {
				t.Fatalf("Dispatch request = %s %s, want POST %s", got.method, got.target, tc.path)
			}
			requireDPoP(t, upstream.URL, listenerRequest{method: got.method, path: tc.path, header: got.header}, tc.want)
		})
	}
	if got := trades.Load(); got != 3 {
		t.Errorf("delegation trades = %d, want 3 (two sessions and one renewal)", got)
	}
}

func answerFactoryFixture(cfg config.Config, creds credentials) answerloop.Config {
	w := &workflowRuntime{log: quietLogger()}
	p := plan{listener: creds.listener, answerDelegations: creds.answers}
	return w.answersLoop(cfg, p, &supervision{}, nil, daemonDispatchClient(cfg, creds.dispatch, "", w.log), ghTools{}, nil)
}

func TestDelegatedDispatchToolUsesPaneDashboard(t *testing.T) {
	const dashboard = "https://dispatch.public.example"
	for _, runtime := range []config.Runtime{
		{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{"DISPATCH_PUBLIC_URL": dashboard}}},
		{Name: "kubernetes", Kubernetes: &config.Kubernetes{Pod: config.PodConfig{Env: map[string]string{"DISPATCH_PUBLIC_URL": dashboard}}}},
	} {
		t.Run(runtime.Name, func(t *testing.T) {
			cfg := brokerConfig("https://dispatch.internal.example")
			cfg.Runtime, cfg.Answers = runtime, &config.Answers{}
			got := answersDispatchTools(cfg, dispatchFound{dispatch: "/bin/dispatch"}, &answerDelegations{}, nil, quietLogger()).(dispatchTools)
			if got.host.PublicURL != dashboard || got.host.URL != cfg.DispatchURL {
				t.Fatalf("tool endpoint=%q, public URL=%q; want %q and %q", got.host.URL, got.host.PublicURL, cfg.DispatchURL, dashboard)
			}
		})
	}
}

func TestAnswerDelegationRefusalAndTimeoutSendNothing(t *testing.T) {
	const fixtureToken = "session-success-token"
	for _, tc := range []struct {
		name, code string
		status     int
		terminal   bool
	}{
		{"success", "", http.StatusOK, false},
		{"unregistered", "DELEGATION_SUBJECT_NOT_REGISTERED", http.StatusBadRequest, true},
		{"no evidence", "DELEGATION_SUBJECT_EVIDENCE_MISSING", http.StatusBadRequest, true},
		{"issuer removed", "DELEGATION_SUBJECT_ISSUER_NOT_NAMED", http.StatusBadRequest, true},
		{"account removed", "DELEGATION_SUBJECT_ACCOUNT_UNLISTED", http.StatusBadRequest, true},
		{"moved project", "DELEGATION_SUBJECT_PROJECT_MISMATCH", http.StatusBadRequest, true},
		{"name held", "DELEGATION_SUBJECT_NAME_HELD", http.StatusBadRequest, true},
		{"membership held", "DELEGATION_SUBJECT_HELD", http.StatusBadRequest, true},
		{"project unseen", "DELEGATION_SUBJECT_PROJECT_UNSEEN", http.StatusBadRequest, true},
		{"session mismatch", "DELEGATION_SUBJECT_SESSION_MISMATCH", http.StatusBadRequest, true},
		{"actor expired", "DELEGATION_ACTOR_NOT_A_DAEMON", http.StatusBadRequest, false},
		{"grant rollout", "DELEGATION_REQUEST_INVALID", http.StatusBadRequest, false},
		{"unknown code", "DELEGATION_SUBJECT_FUTURE", http.StatusBadRequest, false},
		{"auth rollout", "DELEGATION_SUBJECT_NOT_REGISTERED", http.StatusForbidden, false},
		{"request timeout", "DELEGATION_SUBJECT_NOT_REGISTERED", http.StatusRequestTimeout, false},
		{"throttled", "DELEGATION_SUBJECT_NOT_REGISTERED", http.StatusTooManyRequests, false},
		{"server unavailable", "DELEGATION_SUBJECT_NOT_REGISTERED", http.StatusServiceUnavailable, false},
		{"unreachable", "BROKER_TRADE_UNREACHABLE", 0, false},
		{"timeout", "BROKER_TRADE_TIMEOUT", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs testlog.Buffer
			upstream := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
			listener := newCredentialListener(t)
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !checkAnswerTrade(t, r) {
					status, token := mintsTheDaemonsToken(0)
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(token)
					return
				}
				switch {
				case tc.name == "timeout":
					<-r.Context().Done()
				case tc.status != http.StatusOK:
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": "invalid_grant", "error_description": "must not print " + daemonBrokerToken})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fixtureToken, "token_type": "DPoP", "expires_in": 60, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token"})
				}
			}))
			defer broker.Close()
			cfg := listenerBrokerConfig(listener.URL)
			cfg.DispatchURL, cfg.DispatchTokenBroker = upstream.URL, true
			cfg.Answers = &config.Answers{}
			creds, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.URL)), slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil {
				t.Fatal(err)
			}
			const session = "ses_stopped"
			if tc.name == "unreachable" {
				broker.Close()
			}
			loop := answerFactoryFixture(cfg, creds)
			client := loop.ReplyDispatch(session)
			check := func(name string, err error, before, after int) {
				t.Helper()
				if tc.code == "" {
					if err != nil || after != before+1 {
						t.Errorf("%s successful trade: %d new requests, error=%v; want one delegated write", name, after-before, err)
					}
					return
				}
				if err == nil || after != before {
					t.Errorf("%s refused trade: %d new requests, error=%v; want a reply error and no write", name, after-before, err)
				}
				if terminal := errors.Is(err, answerloop.ErrDelegationRefused); terminal != tc.terminal {
					t.Errorf("%s terminal=%t for %v, want %t", name, terminal, err, tc.terminal)
				}
				if got := logs.String(); !strings.Contains(got, "session="+session+" code="+tc.code) || strings.Contains(got, daemonBrokerToken) ||
					(err != nil && strings.Contains(err.Error(), daemonBrokerToken)) {
					t.Error("trade failure must report the session and safe code but not token material")
				}
			}
			boot := upstream.received()
			if len(boot) == 0 {
				t.Fatal("no authenticated Dispatch boot reads")
			}
			for _, req := range boot {
				if req.method != http.MethodGet {
					t.Fatalf("unexpected Dispatch write before the reply: %s %s", req.method, req.target)
				}
			}
			beforeEnvoy := len(listener.received())
			err = client.ReplyToMessage(t.Context(), "message-id", 1, session, "answer")
			writes := upstream.received()[len(boot):]
			check("Dispatch", err, 0, len(writes))
			if len(writes) == 1 {
				got := writes[0]
				if got.method != http.MethodPost || got.target != "/api/v1/messages/message-id/reply" {
					t.Fatalf("unexpected delegated call: %s %s", got.method, got.target)
				}
				requireDPoP(t, upstream.URL, listenerRequest{method: got.method, path: got.target, header: got.header}, fixtureToken)
			}
			if tc.code != "" {
				var transportErr *dispatch.TransientError
				if !errors.As(err, &transportErr) {
					t.Errorf("Dispatch error %v did not go through its transport wrapper", err)
				}
			}
			err = loop.ReplyEnvoy(session).Send(t.Context(), notify.Message{Target: "ses_asker", SourceSession: session, Text: "answer"})
			check("Envoy", err, beforeEnvoy, len(listener.received()))
		})
	}
}

func TestDelegatedEnvoyReplyDistinguishesPolicyFromAuthRollout(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		terminal   bool
	}{
		{"policy", `{"code":"DELEGATION_ONLY_TOKEN","error":"out of scope"}`, http.StatusForbidden, true},
		{"authentication", `{"code":"TOKEN_NOT_ACTIVE","error":"token expired"}`, http.StatusUnauthorized, false},
		{"auth rollout", `{"error":"forbidden"}`, http.StatusForbidden, false},
		{"no target", `{"error":"no such session"}`, http.StatusNotFound, true},
		{"request timeout", `{"code":"DELEGATION_ONLY_TOKEN"}`, http.StatusRequestTimeout, false},
		{"throttled", `{"code":"DELEGATION_ONLY_TOKEN"}`, http.StatusTooManyRequests, false},
		{"unavailable", `{"code":"DELEGATION_ONLY_TOKEN"}`, http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int64
			const token, session = "delegated-envoy-fixture", "ses_stopped"
			const prefix = "/envoy"
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != prefix+"/v1/messages/send" || r.Header.Get("Authorization") != "DPoP "+token {
					t.Error("listener did not receive the delegated reply")
				}
				sends.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer listener.Close()
			origin, err := url.Parse(listener.URL + prefix)
			if err != nil {
				t.Fatal(err)
			}
			delegations := &answerDelegations{envoyURL: origin, proof: http.DefaultTransport}
			delegations.cached.Store(session, &answerDelegation{access: token, expires: time.Now().Add(time.Minute)})
			envoy := notify.NewWithTransport(origin.String(), delegations.transport(session), session)
			err = envoy.Send(t.Context(), notify.Message{Target: "ses_asker", SourceSession: session, Text: "answer"})
			terminal := errors.Is(err, answerloop.ErrDelegationRefused) || errors.Is(err, notify.ErrRefused)
			if err == nil || terminal != tc.terminal || sends.Load() != 1 {
				t.Fatalf("Envoy reply sent %d times, terminal=%t, err=%v; want one send and terminal=%t", sends.Load(), terminal, err, tc.terminal)
			}
			if cached := delegations.held(session) != nil; cached != (tc.status != http.StatusUnauthorized) {
				t.Errorf("delegation cached after HTTP %d = %t; only a rejected credential should be evicted", tc.status, cached)
			}
		})
	}
}

func checkAnswerTrade(t *testing.T, r *http.Request) bool {
	t.Helper()
	if err := r.ParseForm(); err != nil {
		t.Errorf("parse token form: %v", err)
		return false
	}
	if r.Form.Get("actor_token") == "" {
		return false
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" || r.Header.Get("DPoP") == "" ||
		r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" ||
		r.Form.Get("actor_token") != daemonBrokerToken ||
		r.Form.Get("actor_token_type") != "urn:ietf:params:oauth:token-type:access_token" ||
		r.Form.Get("subject_token_type") != "urn:envoy:params:oauth:token-type:registered-session" ||
		r.Form.Get("requested_token_type") != "urn:ietf:params:oauth:token-type:access_token" || r.Form.Get("subject_token") == "" {
		t.Error("the delegation request does not match the broker's token exchange contract")
	}
	return true
}
