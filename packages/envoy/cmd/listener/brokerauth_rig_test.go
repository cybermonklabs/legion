package main

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type brokerRig struct {
	deps    *listenerDeps
	handler http.Handler
	open    http.Handler
	daemon  http.Handler
	routes  *http.ServeMux
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	logs    *logtest.Buffer
}

func newBrokerRig(t *testing.T) *brokerRig {
	t.Helper()
	return newBrokerRigWith(t)
}

func newBrokerRigWith(t *testing.T, options ...bus.ConnectOption) *brokerRig {
	t.Helper()
	client := setupPublishTestClient(t, options...)
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the interest and role registry: %v", err)
	}
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm the interest and role claim caches: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm the session cache: %v", err)
	}
	agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{
		client:       client,
		registry:     registry,
		sessions:     sessions,
		consumers:    setupSessionConsumers(t, client),
		legionAgents: newLegionAgentRegistry(agents),
	}))
	holdDeliveryBounds(deps.delivery)

	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        broker.Server.URL,
		AccountTokenFile: accountFile,
		Origin:           listenerBrokerOrigin,
	})
	if err := tokens.open(t.Context(), client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}

	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, "test-machine", logger)
	return &brokerRig{
		deps:    deps,
		handler: apiAuth(listenerAPIAuth{brokers: tokens, logger: logger}, routes),
		open:    apiAuth(listenerAPIAuth{logger: logger}, routes),
		daemon:  apiAuth(listenerAPIAuth{token: listenerTestToken, brokers: tokens, logger: logger}, routes),
		routes:  routes,
		broker:  broker,
		caller:  ciphertokentest.NewCaller(t),
		logs:    logs,
	}
}

func (r *brokerRig) register(t *testing.T, sessionID string) {
	t.Helper()
	if err := r.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func (r *brokerRig) send(t *testing.T, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return r.call(t, r.handler, http.MethodPost, token, path, body)
}

func (r *brokerRig) call(t *testing.T, handler http.Handler, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, method, path, token, body))
	return recorder
}

func TestBrokerTokenBindsEveryWriteRouteToTheSessionItNames(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		bound    = "ses_rig_bound"
		other    = "ses_rig_other"
		target   = "ses_rig_target"
		service  = "ses_rig_service"
		token    = "access-token-of-the-bound-session"
		revoked  = "access-token-revoked"
		machines = "access-token-of-a-machine"
	)
	rig.broker.Says(token, sessionAnswer(bound, "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(revoked, ciphertoken.Introspection{Active: false})
	rig.broker.Says(machines, serviceAnswer(service, "example-fleet", rig.caller.JKT()))
	rig.register(t, bound)
	rig.register(t, service)
	rig.register(t, target)
	rig.register(t, other)

	routes := []struct {
		name string
		path string
		body func(session string) string
	}{
		{name: "subscribe", path: "/v1/interests/subscribe", body: func(s string) string {
			return `{"session_id":"` + s + `","topics":["notifications.github.rig"],` +
				`"delivery":{"consumer":true,"epoch":"rig"}}`
		}},
		{name: "unsubscribe", path: "/v1/interests/unsubscribe", body: func(s string) string {
			return `{"session_id":"` + s + `","topics":["notifications.github.rig"]}`
		}},
		{name: "roles/set", path: "/v1/roles/set", body: func(s string) string {
			return `{"session_id":"` + s + `","role":"rig-role"}`
		}},
		{name: "messages/send", path: "/v1/messages/send", body: func(s string) string {
			return `{"target_session":"` + target + `","source_session":"` + s + `","message":"a message of the rig"}`
		}},
		{name: "messages/publish", path: "/v1/messages/publish", body: func(s string) string {
			return `{"topic":"notifications.team.rig","source_session":"` + s + `","message":"a message of the rig"}`
		}},
	}

	for _, route := range routes {
		t.Run(route.name+" acts as the session the token names", func(t *testing.T) {
			answer := rig.send(t, token, route.path, route.body(bound))
			if answer.Code != http.StatusOK {
				t.Fatalf("POST %s as %s: status = %d, want 200; body = %s", route.path, bound, answer.Code, answer.Body.String())
			}
		})
		t.Run(route.name+" refuses the session the token does not name", func(t *testing.T) {
			before := rig.logs.Len()
			answer := rig.send(t, token, route.path, route.body(other))
			if answer.Code != http.StatusForbidden {
				t.Fatalf("POST %s as %s: status = %d, want 403; body = %s", route.path, other, answer.Code, answer.Body.String())
			}
			if body := answer.Body.String(); !strings.Contains(body, bound) || !strings.Contains(body, other) {
				t.Fatalf("POST %s as %s: body = %s, want it to name both sessions", route.path, other, body)
			}
			logged := rig.logs.String()[before:]
			if !strings.Contains(logged, "listener: broker token acts as another session") {
				t.Fatalf("POST %s as %s logged no refusal line: %s", route.path, other, logged)
			}
			if strings.Contains(logged, token) {
				t.Fatalf("the refusal line repeats the access token: %s", logged)
			}
		})
	}

	t.Run("a token naming a service and no person acts as its own session", func(t *testing.T) {
		answer := rig.send(t, machines, "/v1/interests/subscribe", `{"session_id":"`+service+`","topics":[],"delivery":{"consumer":true,"epoch":"rig"}}`)
		if answer.Code != http.StatusOK {
			t.Fatalf("a service-only token subscribing as %s: status = %d, want 200; body = %s", service, answer.Code, answer.Body.String())
		}
		refused := rig.send(t, machines, "/v1/interests/subscribe", `{"session_id":"`+other+`","topics":[]}`)
		if refused.Code != http.StatusForbidden {
			t.Fatalf("a service-only token subscribing as %s: status = %d, want 403; body = %s", other, refused.Code, refused.Body.String())
		}
	})

	t.Run("a revoked token reaches no route", func(t *testing.T) {
		answer := rig.send(t, revoked, "/v1/interests/subscribe", `{"session_id":"`+bound+`","topics":[]}`)
		if answer.Code != http.StatusUnauthorized {
			t.Fatalf("a revoked token: status = %d, want 401; body = %s", answer.Code, answer.Body.String())
		}
		if _, err := rig.deps.registry.Get(testwait.Context(t), bound); err != nil {
			t.Fatalf("read %s's interests after the refusal: %v", bound, err)
		}
	})

	t.Run("a request presenting no token keeps the open listener's rule", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
			strings.NewReader(`{"session_id":"`+other+`","topics":[],"delivery":{"consumer":true,"epoch":"rig"}}`))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		if answer.Code != http.StatusOK {
			t.Fatalf("an unauthenticated subscribe naming any session: status = %d, want 200; body = %s", answer.Code, answer.Body.String())
		}
	})

	t.Run("the read routes that name another session by design are not narrowed", func(t *testing.T) {
		for _, path := range []string{"/v1/registry/" + other, "/v1/interests/" + other, "/v1/sessions"} {
			signed := rig.caller.Signed(t, http.MethodGet, listenerBrokerOrigin+path, token)
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Host = "127.0.0.1:9020"
			request.Header.Set("Authorization", signed.Header.Get("Authorization"))
			request.Header.Set("DPoP", signed.Header.Get("DPoP"))
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, request)
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s under a token naming %s: status = %d, want 200; body = %s", path, bound, answer.Code, answer.Body.String())
			}
		}
	})

	t.Run("a session's interests are removed only under the token that names it", func(t *testing.T) {
		refused := rig.call(t, rig.handler, http.MethodDelete, token, "/v1/interests/"+other, "")
		if refused.Code != http.StatusForbidden {
			t.Fatalf("DELETE /v1/interests/%s under a token naming %s: status = %d, want 403; body = %s",
				other, bound, refused.Code, refused.Body.String())
		}
		if _, err := rig.deps.registry.Get(testwait.Context(t), other); err != nil {
			t.Fatalf("read %s's interests after the refusal: %v", other, err)
		}
		own := rig.call(t, rig.handler, http.MethodDelete, token, "/v1/interests/"+bound, "")
		if own.Code != http.StatusNoContent {
			t.Fatalf("DELETE /v1/interests/%s under its own token: status = %d, want 204; body = %s",
				bound, own.Code, own.Body.String())
		}
	})

	t.Run("a session registration is removed only under the token that names it", func(t *testing.T) {
		refused := rig.call(t, rig.handler, http.MethodDelete, token, "/v1/sessions/"+other, "")
		if refused.Code != http.StatusForbidden {
			t.Fatalf("DELETE /v1/sessions/%s under a token naming %s: status = %d, want 403; body = %s",
				other, bound, refused.Code, refused.Body.String())
		}
		if _, err := rig.deps.sessions.Refresh(testwait.Context(t), other); err != nil {
			t.Fatalf("%s's registration after the refusal: %v", other, err)
		}
		own := rig.call(t, rig.handler, http.MethodDelete, token,
			"/v1/sessions/"+bound+"?client_instance_id=4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a", "")
		if own.Code != http.StatusOK {
			t.Fatalf("DELETE /v1/sessions/%s under its own token: status = %d, want 200; body = %s",
				bound, own.Code, own.Body.String())
		}
		if !strings.Contains(own.Body.String(), `"deleted":true`) {
			t.Fatalf("DELETE /v1/sessions/%s answered %s, want the registration gone", bound, own.Body.String())
		}
	})

	t.Run("a listener with no broker setting reads no credential out of the same request", func(t *testing.T) {
		asked := rig.broker.Count()
		answer := rig.call(t, rig.open, http.MethodPost, token, "/v1/interests/subscribe",
			`{"session_id":"`+other+`","topics":[],"delivery":{"consumer":true,"epoch":"rig"}}`)
		if answer.Code != http.StatusOK {
			t.Fatalf("subscribing as %s under a DPoP presentation to a listener that takes no broker token: status = %d, want 200; body = %s",
				other, answer.Code, answer.Body.String())
		}
		if asked != rig.broker.Count() {
			t.Fatalf("the listener that takes no broker token made %d introspections, want none", rig.broker.Count()-asked)
		}
	})
}

func TestNoBrokerTokenWritesTheLegionAgentRegistry(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		bound = "ses_rig_legion_bound"
		other = "ses_rig_legion_other"
		token = "access-token-of-a-legion-session"
	)
	rig.broker.Says(token, sessionAnswer(bound, "ada@example.com", rig.caller.JKT()))
	writes := []struct{ name, path, body string }{
		{"an entry naming another session", "/v1/legion/agents/sessions/" + other,
			legionEntry(other, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")},
		{"an entry naming the token's own session", "/v1/legion/agents/sessions/" + bound,
			legionEntry(bound, "INFRA-204", "tester", "2026-10-26T03:00:00Z")},
		{"a batch", "/v1/legion/agents", `{"entries":[` + legionEntry(other, "INFRA-204", "implementer", "2026-10-26T03:00:00Z") + `]}`},
		{"a project's answering record", "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`},
	}
	const refusedLine = "listener: broker token of a session writes the Legion agent registry"
	for _, write := range writes {
		before := rig.logs.Len()
		refused := rig.call(t, rig.handler, http.MethodPut, token, write.path, write.body)
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), bound) {
			t.Fatalf("%s under a broker token of %s: status = %d, body = %s; want 403 naming the session",
				write.name, bound, refused.Code, refused.Body.String())
		}
		var lines []string
		for line := range strings.SplitSeq(rig.logs.String()[before:], "\n") {
			if strings.Contains(line, refusedLine) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], `"token_session":"`+bound+`"`) ||
			!strings.Contains(lines[0], `"path":"`+write.path+`"`) || strings.Contains(lines[0], token) {
			t.Fatalf("%s logged %q, want one refusal line naming %s and %s and not the token", write.name, lines, bound, write.path)
		}
	}
	agents := rig.deps.legionAgents.store()
	for _, session := range []string{bound, other} {
		if _, err := agents.Entry(testwait.Context(t), session); !errors.Is(err, legionagents.ErrNotFound) {
			t.Fatalf("after the refusals the registry read of %s answered %v, want no entry", session, err)
		}
	}
	if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || found {
		t.Fatalf("after the refusals the project infra's record is found %t (%v), want none", found, err)
	}

	for _, write := range writes {
		request := httptest.NewRequest(http.MethodPut, write.path, strings.NewReader(write.body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
		answer := httptest.NewRecorder()
		rig.daemon.ServeHTTP(answer, request)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s under the daemon's bearer: status = %d, body = %s; want 200", write.name, answer.Code, answer.Body.String())
		}
	}
	if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found {
		t.Fatalf("after the daemon's writes the project infra's record is found %t (%v), want it stored", found, err)
	}
}

func TestADaemonsBrokerTokenWritesTheRegistryOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		daemonToken  = "access-token-of-the-infra-daemon"
		sessionToken = "access-token-of-an-infra-agent"
		own          = "ses_rig_daemon_own"
		other        = "ses_rig_daemon_other"
		foreignIssue = "ses_rig_daemon_foreign_issue"
		agent        = "ses_rig_daemon_agent"
	)
	rig.broker.Says(daemonToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(sessionToken, sessionAnswer(agent, "ada@example.com", rig.caller.JKT()))
	otherEntry := `{"session_id":"` + other + `","legion_project":"acme","issue":"ACME-7","role":"implementer",` +
		`"role_token":"legion-acme-acme-7-implementer","title":"Legion implementer · ACME-7","harness":"omp","started_at":"2026-10-26T03:00:00Z"}`
	for _, write := range []struct {
		name, token, path, body string
		want                    int
	}{
		{"its own project's entry", daemonToken, "/v1/legion/agents/sessions/" + own, legionEntry(own, "INFRA-204", "implementer", "2026-10-26T03:00:00Z"), http.StatusOK},
		{"a batch of its own project's entry", daemonToken, "/v1/legion/agents", `{"entries":[` + legionEntry(own, "INFRA-204", "implementer", "2026-10-26T03:00:00Z") + `]}`, http.StatusOK},
		{"its own project's answering record", daemonToken, "/v1/legion/projects/infra", `{"answering":false,"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusOK},
		{"another project's entry", daemonToken, "/v1/legion/agents/sessions/" + other, otherEntry, http.StatusForbidden},
		{"a batch holding another project's entry", daemonToken, "/v1/legion/agents", `{"entries":[` + otherEntry + `]}`, http.StatusForbidden},
		{"another project's answering record", daemonToken, "/v1/legion/projects/acme", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusForbidden},
		{"its own project's entry of another project's issue", daemonToken, "/v1/legion/agents/sessions/" + foreignIssue, legionEntry(foreignIssue, "ACME-7", "implementer", "2026-10-26T03:00:00Z"), http.StatusBadRequest},
		{"a batch holding its own project's entry of another project's issue", daemonToken, "/v1/legion/agents", `{"entries":[` + legionEntry(foreignIssue, "ACME-7", "implementer", "2026-10-26T03:00:00Z") + `]}`, http.StatusBadRequest},
		{"a session's token writing an entry of that project", sessionToken, "/v1/legion/agents/sessions/" + agent, legionEntry(agent, "INFRA-204", "tester", "2026-10-26T03:00:00Z"), http.StatusForbidden},
	} {
		if answer := rig.call(t, rig.handler, http.MethodPut, write.token, write.path, write.body); answer.Code != write.want {
			t.Errorf("%s: status = %d, body = %s; want %d", write.name, answer.Code, answer.Body.String(), write.want)
		}
	}
	agents := rig.deps.legionAgents.store()
	if _, err := agents.Entry(testwait.Context(t), own); err != nil {
		t.Errorf("the daemon's own project's entry reads %v, want it stored", err)
	}
	if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found {
		t.Errorf("the daemon's own project's record is found %t (%v), want it stored", found, err)
	}
	for _, session := range []string{other, foreignIssue, agent} {
		if _, err := agents.Entry(testwait.Context(t), session); !errors.Is(err, legionagents.ErrNotFound) {
			t.Errorf("the refused entry of %s reads %v, want no entry", session, err)
		}
	}
	if _, found, err := agents.Project(testwait.Context(t), "acme"); err != nil || found {
		t.Errorf("another project's record is found %t (%v), want none", found, err)
	}
}

func TestTrustedProxyRegistryWritesRequireBrokerToken(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		token   = "access-token-of-the-proxied-infra-daemon"
		proxy   = "10.129.0.7:40001"
		single  = "ses_proxy_single"
		batched = "ses_proxy_batch"
	)
	rig.broker.Says(token, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	handler := apiAuth(listenerAPIAuth{
		brokers:        listenerBrokerTokens(t, rig.broker),
		trustedProxies: []netip.Prefix{trustedProxyRange},
		logger:         logging.NewWithWriter("test-machine", rig.logs),
	}, rig.routes)
	agents := rig.deps.legionAgents.store()
	for _, write := range []struct {
		name, path, body, session string
	}{
		{"single entry", "/v1/legion/agents/sessions/" + single,
			legionEntry(single, "INFRA-204", "implementer", "2026-10-26T03:00:00Z"), single},
		{"batch", "/v1/legion/agents",
			`{"entries":[` + legionEntry(batched, "INFRA-204", "tester", "2026-10-26T03:00:00Z") + `]}`, batched},
		{"project", "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`, ""},
	} {
		t.Run(write.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, write.path, strings.NewReader(write.body))
			request.Host = "127.0.0.1:9020"
			request.RemoteAddr = proxy
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Forwarded-For", forwardedFor("203.0.113.9"))
			refused := httptest.NewRecorder()
			handler.ServeHTTP(refused, request)
			if refused.Code != http.StatusUnauthorized {
				t.Fatalf("no credential through the proxy: status = %d, body = %s; want 401", refused.Code, refused.Body.String())
			}
			if write.session != "" {
				if _, err := agents.Entry(testwait.Context(t), write.session); !errors.Is(err, legionagents.ErrNotFound) {
					t.Fatalf("entry after refusal = %v, want no entry", err)
				}
			} else if _, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || found {
				t.Fatalf("project after refusal: found %t, error %v; want no record", found, err)
			}

			request = brokerTokenRequest(t, rig.caller, http.MethodPut, write.path, token, write.body)
			request.RemoteAddr = proxy
			request.Header.Set("X-Forwarded-For", forwardedFor("203.0.113.9"))
			admitted := httptest.NewRecorder()
			handler.ServeHTTP(admitted, request)
			if admitted.Code != http.StatusOK {
				t.Fatalf("daemon token through the proxy: status = %d, body = %s; want 200", admitted.Code, admitted.Body.String())
			}
			if write.session != "" {
				if _, err := agents.Entry(testwait.Context(t), write.session); err != nil {
					t.Fatalf("entry after daemon write = %v, want it stored", err)
				}
			} else if record, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found || !record.Answering {
				t.Fatalf("project after daemon write = %+v, found %t, error %v; want answering record", record, found, err)
			}
		})
	}
	request := httptest.NewRequest(http.MethodPut, "/v1/legion/projects/infra",
		strings.NewReader(`{"answering":false,"updated_at":"2026-10-26T05:00:00Z"}`))
	request.Host = "127.0.0.1:9020"
	request.RemoteAddr = "192.0.2.10:40002"
	request.Header.Set("Content-Type", "application/json")
	direct := httptest.NewRecorder()
	handler.ServeHTTP(direct, request)
	if direct.Code != http.StatusOK {
		t.Fatalf("no credential outside the proxy: status = %d, body = %s; want 200", direct.Code, direct.Body.String())
	}
	if record, found, err := agents.Project(testwait.Context(t), "infra"); err != nil || !found || record.Answering {
		t.Fatalf("project after direct write = %+v, found %t, error %v; want answering false", record, found, err)
	}
}

const v1RoutePatterns = 19

const walkSession = "<session>"

var v1Walk = []struct {
	method  string
	path    string
	pattern string
	body    string
}{
	{http.MethodPost, "/v1/interests/subscribe", "/v1/interests/subscribe",
		`{"session_id":"<session>","topics":["notifications.github.rig"],"delivery":{"consumer":true,"epoch":"rig"}}`},
	{http.MethodPost, "/v1/interests/unsubscribe", "/v1/interests/unsubscribe",
		`{"session_id":"<session>","topics":["notifications.github.rig"]}`},
	{http.MethodPost, "/v1/roles/set", "/v1/roles/set", `{"session_id":"<session>","role":"rig-walk-role"}`},
	{http.MethodPost, "/v1/roles/set-if-holder", "/v1/roles/set-if-holder", `{"session_id":"<session>","role":"rig-walk-role","if_holder_session_id":"<session>"}`},
	{http.MethodGet, "/v1/roles/rig-walk-role", "/v1/roles/", ""},
	{http.MethodGet, "/v1/registry/<session>", "/v1/registry/", ""},
	{http.MethodGet, "/v1/legion/agents?issue=INFRA-3825", "/v1/legion/agents", ""},
	{http.MethodPut, "/v1/legion/agents", "/v1/legion/agents", `{"entries":[]}`},
	{http.MethodGet, "/v1/legion/agents/sessions/<session>", "/v1/legion/agents/sessions/", ""},
	{http.MethodPut, "/v1/legion/agents/sessions/<session>", "/v1/legion/agents/sessions/", `{"session_id":"<session>"}`},
	{http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-3825-tester", "/v1/legion/agents/roles/", ""},
	{http.MethodPut, "/v1/legion/projects/infra", "/v1/legion/projects/", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`},
	{http.MethodGet, "/v1/interests/<session>", "/v1/interests/", ""},
	{http.MethodDelete, "/v1/interests/<session>", "/v1/interests/", ""},
	{http.MethodGet, "/v1/sessions", "/v1/sessions", ""},
	{http.MethodPost, "/v1/messages/send", "/v1/messages/send",
		`{"target_session":"<session>","source_session":"<session>","message":"a message of the walk"}`},
	{http.MethodPost, "/v1/messages/publish", "/v1/messages/publish",
		`{"topic":"notifications.team.rig","source_session":"<session>","message":"a message of the walk"}`},
	{http.MethodDelete, "/v1/sessions/<session>", "/v1/sessions/", ""},
	{http.MethodGet, "/v1/sessions/<session>/relay", relaySocketPattern, ""},
	{http.MethodGet, "/v1/sessions/<session>/successors", sessionSuccessorsPattern, ""},
	{http.MethodGet, "/v1", "/v1", ""},
	{http.MethodGet, "/v1/no-such-route", "/v1/", ""},
}

type walkToken struct {
	what    string
	token   string
	session string
}

func walkEveryV1Route(t *testing.T, rig *brokerRig, refused []walkToken, control walkToken) {
	t.Helper()
	for _, route := range v1Walk {
		t.Run(route.method+" "+route.pattern, func(t *testing.T) {
			as := func(id string) (string, string) {
				return strings.ReplaceAll(route.path, walkSession, id), strings.ReplaceAll(route.body, walkSession, id)
			}
			path, _ := as(control.session)
			if _, pattern := rig.routes.Handler(httptest.NewRequest(route.method, path, nil)); pattern != route.pattern {
				t.Fatalf("%s %s resolves to the pattern %q, want %q: the list no longer names what registerV1Routes registers",
					route.method, path, pattern, route.pattern)
			}

			for _, presented := range refused {
				path, body := as(presented.session)
				before := rig.logs.Len()
				answered := rig.call(t, rig.handler, route.method, presented.token, path, body)
				if answered.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s under %s: status = %d, want 401; body = %s", route.method, path, presented.what, answered.Code, answered.Body.String())
				}
				assertBrokerRejectionLog(t, rig.logs.String()[before:], "not_a_session", presented.token, "")
			}

			path, body := as(control.session)
			before := rig.logs.Len()
			admitted := rig.call(t, rig.handler, route.method, control.token, path, body)
			if admitted.Code == http.StatusUnauthorized {
				t.Fatalf("%s %s under %s: status = 401, want anything but; body = %s", route.method, path, control.what, admitted.Body.String())
			}
			assertBrokerRejectionLog(t, rig.logs.String()[before:], "", control.token, "")
			t.Logf("%s %s: %d refused tokens 401, %s %d", route.method, path, len(refused), control.what, admitted.Code)
		})
	}
}

func TestAPIAuthRefusesAReadOnlyTokenOnEveryV1Route(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		reader        = "ses_rig_reader"
		named         = "ses_rig_named"
		readOnlyToken = "access-token-that-only-reads"
		namedToken    = "access-token-of-a-named-project"
	)
	rig.broker.Says(readOnlyToken, readOnlyAnswer(reader, "example-reader", rig.caller.JKT()))
	rig.broker.Says(namedToken, serviceAnswer(named, "example-fleet", rig.caller.JKT()))
	rig.register(t, reader)
	rig.register(t, named)
	walkEveryV1Route(t, rig, []walkToken{{"a read-only token", readOnlyToken, reader}},
		walkToken{"a named project's token", namedToken, named})
}

func TestAPIAuthRefusesAResultsTokenOnEveryV1Route(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		results      = "ses_rig_results"
		named        = "ses_rig_named"
		resultsToken = "access-token-that-writes-results"
		namedToken   = "access-token-of-a-named-project"
	)
	rig.broker.Says(resultsToken, resultsAnswer(results, rig.caller.JKT()))
	rig.broker.Says(namedToken, serviceAnswer(named, "example-fleet", rig.caller.JKT()))
	rig.register(t, results)
	rig.register(t, named)
	walkEveryV1Route(t, rig, []walkToken{{"a results token", resultsToken, results}},
		walkToken{"a named project's token", namedToken, named})
}

func TestAPIAuthRefusesANarrowedTokenOfEveryKindOnEveryV1Route(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		narrowedSession = "ses_rig_narrowed"
		named           = "ses_rig_named"
		namedToken      = "access-token-of-a-named-project"
	)
	answers := ciphertokentest.NarrowedAnswers(t, rig.caller.JKT(), narrowedSession, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).Unix())
	var refused []walkToken
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		token := "access-token-narrowed-from-a-" + kind
		rig.broker.Says(token, answers[kind])
		refused = append(refused, walkToken{"a token narrowed from a " + kind, token, narrowedSession})
	}
	rig.broker.Says(namedToken, serviceAnswer(named, "example-fleet", rig.caller.JKT()))
	rig.register(t, narrowedSession)
	rig.register(t, named)
	walkEveryV1Route(t, rig, refused, walkToken{"a named project's token", namedToken, named})
}

func TestSpentProofsRefuseAProofTheBucketAlreadyHolds(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	open := func() spentProofs {
		kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, js, &natsgo.KeyValueConfig{
			Bucket: bus.DPoPProofBucket, TTL: spentProofRetention, Storage: natsgo.FileStorage, Replicas: 1,
		})
		if err != nil {
			t.Fatalf("open %s: %v", bus.DPoPProofBucket, err)
		}
		return spentProofs{kv: kv}
	}
	first, second := open(), open()
	ctx := testwait.Context(t)
	expiry := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	used, err := first.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/send", expiry)
	if err != nil || used {
		t.Fatalf("the first sight of a proof = (%t, %v), want (false, nil)", used, err)
	}
	used, err = second.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/send", expiry)
	if err != nil || !used {
		t.Fatalf("the same proof at the other listener = (%t, %v), want (true, nil)", used, err)
	}
	used, err = second.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/publish", expiry)
	if err != nil || used {
		t.Fatalf("the same jti on another target URI = (%t, %v), want (false, nil)", used, err)
	}
	status, err := first.kv.Status()
	if err != nil {
		t.Fatalf("read the bucket's status: %v", err)
	}
	if status.TTL() != spentProofRetention {
		t.Fatalf("the bucket's TTL = %s, want %s", status.TTL(), spentProofRetention)
	}
}

func TestBrokerTokensRefuseABusWithNoJetStream(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "", nil, true)
	conn, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatalf("connect to a bus with no JetStream: %v", err)
	}
	t.Cleanup(conn.Close)

	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        "https://broker.example",
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           listenerBrokerOrigin,
	})
	err = tokens.open(t.Context(), conn, 1)
	if err == nil {
		t.Fatal("a listener took broker tokens on a bus with no JetStream")
	}
	if !strings.Contains(err.Error(), EnvBrokerURL) || !strings.Contains(err.Error(), bus.DPoPProofBucket) {
		t.Fatalf("the refusal = %q, want it to name %s and %s", err, EnvBrokerURL, bus.DPoPProofBucket)
	}
	if tokens.verifier.Load() != nil {
		t.Fatal("the credential is live after its bucket could not be opened")
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Authorization", "DPoP some-access-token")
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logtest.Buffer{})},
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })).
		ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}
