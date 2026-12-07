//go:build natslive

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// edgeAgentBrokerStandIn is a stand-in of the secrets broker: it records the path of every request
// it receives and answers each 404.
type edgeAgentBrokerStandIn struct {
	server *httptest.Server

	mu    sync.Mutex
	paths []string
}

func newEdgeAgentBrokerStandIn(t *testing.T) *edgeAgentBrokerStandIn {
	t.Helper()
	b := &edgeAgentBrokerStandIn{}
	b.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.paths = append(b.paths, r.Method+" "+r.URL.Path)
		b.mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(b.server.Close)
	return b
}

func (b *edgeAgentBrokerStandIn) received() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.paths)
}

// TestEdgeNoBrokerRouteForwardsOnlySessionRoutes holds R4 and task a-edge's forward. The edge,
// started from its settings with no broker setting, forwards each of the client's /v1 session
// routes and its own edge-check, with an accepted agent token, to ENVOY_EDGE_UPSTREAM_URL once:
// with its own platform token (ENVOY_EDGE_UPSTREAM_TOKEN_FILE) as the bearer, the caller's agent
// token in Envoy-Agent-Token, and the caller's own Authorization dropped. Every broker path, and
// every listener route the clients do not call, is 404 at the edge with the same token, reaches
// neither the upstream nor the stand-in broker the shared listener behind it is configured with,
// which records no request at all.
func TestEdgeNoBrokerRouteForwardsOnlySessionRoutes(t *testing.T) {
	t.Parallel()
	const (
		project = "PFWD"
		session = "ses_edge_forward"
		role    = "PFWD.legion-pfwd-reviewer"
	)
	broker := newEdgeAgentBrokerStandIn(t)
	accountFile := filepath.Join(t.TempDir(), "broker-account-token")
	if err := os.WriteFile(accountFile, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatalf("write the broker account token: %v", err)
	}
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{sharedEnv: []string{
		"ENVOY_AGENT_SECRETS_URL=" + broker.server.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountFile,
		"ENVOY_PUBLIC_URL=https://shared.example",
	}})
	edge := stack.edges[edgeAgentMachineA]
	for _, entry := range stack.edgeEnv[edgeAgentMachineA] {
		if strings.HasPrefix(entry, "ENVOY_AGENT_SECRETS_") || strings.HasPrefix(entry, "BROKER_") {
			t.Fatalf("the rig started the edge with the broker setting %s", entry)
		}
	}
	hopToken := edgeHopTokenOf(t, stack, edgeAgentMachineA)
	token := newEdgeAgentCredential(t, "ada", "tok-forward", project)
	stack.dispatch.live(t, token)
	client := newEdgeAgentClient()
	named := `{"session_id":"` + session + `","project":"` + project + `","role":"` + role + `"}`

	t.Run("the client's session routes are forwarded once with the edge's own credential", func(t *testing.T) {
		for _, route := range []edgeAgentRoute{
			{method: http.MethodPost, path: "/v1/interests/subscribe", body: consumerRegistration(session, "epoch-"+session, issueTopic(project, project+"-1"))},
			{method: http.MethodPost, path: "/v1/interests/unsubscribe", body: named},
			{method: http.MethodGet, path: "/v1/interests/" + session},
			{method: http.MethodPost, path: sendRoute, body: named},
			{method: http.MethodPost, path: publishRoute, body: named},
			{method: http.MethodPost, path: "/v1/roles/set", body: named},
			{method: http.MethodGet, path: "/v1/roles/" + role},
			{method: http.MethodGet, path: "/v1/sessions"},
			{method: http.MethodPost, path: "/v1/sessions/" + session + "/edge-check", body: named},
			{method: http.MethodDelete, path: "/v1/sessions/" + session},
		} {
			from := time.Now()
			status, _, body := client.call(t, edge.port, route.method, route.path, route.body, bearer(token.token))
			forwarded := stack.upstream.received(from)
			if len(forwarded) != 1 {
				t.Errorf("%s with token %s (answered %d %s): the upstream received %d requests, want the route forwarded once", route, token.id, status, strings.TrimSpace(body), len(forwarded))
				continue
			}
			got := forwarded[0]
			if got.method != route.method || got.path != route.path {
				t.Errorf("%s with token %s: the upstream received %s %s", route, token.id, got.method, got.path)
			}
			if got.authorization != "Bearer "+hopToken {
				t.Errorf("%s with token %s: the forward's Authorization is not the edge's own platform token (ENVOY_EDGE_UPSTREAM_TOKEN_FILE)%s", route, token.id,
					map[bool]string{true: "; it is the caller's own", false: ""}[got.authorization == "Bearer "+token.token])
			}
			if got.agentToken != token.token {
				t.Errorf("%s with token %s: the forward's %s header carries %s, want the caller's token", route, token.id, listenerwire.AgentTokenHeader, stack.dispatch.nameOf(got.agentToken))
			}
		}
	})

	t.Run("every other path is 404 at the edge and reaches neither the upstream nor the broker", func(t *testing.T) {
		from := time.Now()
		for _, route := range []edgeAgentRoute{
			{method: http.MethodPost, path: "/v1/oauth/token", body: named},
			{method: http.MethodPost, path: "/v1/oauth/device_authorization", body: named},
			{method: http.MethodPost, path: "/v1/oauth/revoke", body: named},
			{method: http.MethodPost, path: "/v1/oauth/introspect", body: named},
			{method: http.MethodGet, path: "/v1/project-repositories"},
			{method: http.MethodGet, path: "/v1/secrets/example-secret"},
			{method: http.MethodGet, path: "/v1/registry/" + session},
			{method: http.MethodGet, path: "/v1/sessions/" + session + "/successors"},
			{method: http.MethodDelete, path: "/v1/interests/" + session},
			{method: http.MethodGet, path: "/v1/legion/agents"},
			{method: http.MethodGet, path: "/metrics"},
			{method: http.MethodPost, path: "/webhook/github", body: named},
		} {
			status, _, body := client.call(t, edge.port, route.method, route.path, route.body, bearer(token.token))
			if status != http.StatusNotFound {
				t.Errorf("%s with the accepted token %s: answered %d %s, want 404 at the edge", route, token.id, status, strings.TrimSpace(body))
			}
			requireMentionsNone(t, body, route.String()+" with the accepted token "+token.id, session, project)
		}
		for _, forward := range stack.upstream.received(from) {
			t.Errorf("the edge forwarded %s %s to the shared listener, a path it serves no caller", forward.method, forward.path)
		}
	})

	if paths := broker.received(); len(paths) > 0 {
		t.Errorf("the stand-in broker received %q: nothing of the broker answers through the edge", paths)
	}
}

// edgeHopTokenOf is the platform token machine's edge proves its hop with: the content of the file
// its ENVOY_EDGE_UPSTREAM_TOKEN_FILE names.
func edgeHopTokenOf(t *testing.T, stack *edgeAgentStack, machine string) string {
	t.Helper()
	for _, entry := range stack.edgeEnv[machine] {
		if path, found := strings.CutPrefix(entry, edgeAgentEnvUpstreamTokenFile+"="); found {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the hop token of %s: %v", machine, err)
			}
			return string(raw)
		}
	}
	t.Fatalf("the edge %s was started with no %s", machine, edgeAgentEnvUpstreamTokenFile)
	return ""
}

// requireEdgeStartRefused starts machine's edge from its settings with setting set to value
// beside them, and fails the test unless the edge refuses to start, naming setting.
func requireEdgeStartRefused(t *testing.T, stack *edgeAgentStack, machine, setting, value string) {
	t.Helper()
	refused := startEdgeAgentProcess(t, stack.binary, "an edge started with "+setting, machine,
		append(stack.edgeEnvOf(t, machine), setting+"="+value)...)
	select {
	case <-refused.Exited:
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the edge started with %s beside its edge settings was still running %s later; it must refuse to start:\n%s",
			setting, listenerWaitBound(t), refused.Output.String())
	}
	if out := refused.Output.String(); refused.Cmd.ProcessState.Success() || !strings.Contains(out, setting) {
		t.Errorf("the edge started with %s exited %v, want a refusal naming %s:\n%s", setting, refused.Cmd.ProcessState, setting, out)
	}
}

// TestEdgeNoBrokerRouteStartsWithNoBrokerSetting holds the second clause of R4: the edge holds no
// broker client or URL. It starts from its settings, none of which is a broker setting, and
// serves; an edge started with any broker setting beside them (ENVOY_AGENT_SECRETS_URL, its
// account token file, its Google audience) refuses to start, naming the setting. Control: the edge
// started from its settings alone answers /readyz 200.
func TestEdgeNoBrokerRouteStartsWithNoBrokerSetting(t *testing.T) {
	t.Parallel()
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{noShared: true})
	brokerSettings := []string{EnvBrokerURL, EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience}
	for _, entry := range stack.edgeEnv[edgeAgentMachineA] {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(brokerSettings, name) || strings.HasPrefix(name, "ENVOY_AGENT_SECRETS_") {
			t.Errorf("the edge was started with the broker setting %s", name)
		}
	}
	tokenFile := filepath.Join(t.TempDir(), "broker-account-token")
	if err := os.WriteFile(tokenFile, []byte("a broker account token"), 0o600); err != nil {
		t.Fatalf("write the broker account token file: %v", err)
	}
	for _, row := range []struct{ setting, value string }{
		{EnvBrokerURL, "https://broker.example"},
		{EnvBrokerAccountTokenFile, tokenFile},
		{EnvBrokerGoogleAudience, "https://broker.example"},
	} {
		t.Run(row.setting, func(t *testing.T) {
			t.Parallel()
			requireEdgeStartRefused(t, stack, edgeAgentMachineA, row.setting, row.value)
		})
	}
}
