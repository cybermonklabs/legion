//go:build natslive

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// edgeAgentRoute is one route a request can name at an edge: its method, its path and the body
// it carries, and whether it is the relay socket's upgrade.
type edgeAgentRoute struct {
	method, path, body string
	socket             bool
}

func (r edgeAgentRoute) String() string { return r.method + " " + r.path }

// edgeAgentInventory is every route the listener serves today, each with its pattern filled in
// for session, role and project, and every route the edge forwards (task a-edge, "The forward"):
// the client's /v1 session routes and the edge's own POST /v1/sessions/{session}/edge-check, the
// relay socket, the routes only a shared listener serves (the registry, the Legion agents, the
// successors, the interests' delete, /metrics, the webhooks), the broker's paths, /v1 itself and
// a path no listener has ever served, which stands for any route the edge adds later: the gate
// runs before any route is chosen, so every path but the three health routes is refused without
// an accepted token. Each body names the session and the project, so an answer that echoes a
// request is caught naming them.
func edgeAgentInventory(session, role, project string) []edgeAgentRoute {
	named := `{"session_id":"` + session + `","project":"` + project + `","role":"` + role + `"}`
	return []edgeAgentRoute{
		{method: http.MethodPost, path: "/v1/interests/subscribe", body: consumerRegistration(session, "epoch-"+session, issueTopic(project, project+"-1"))},
		{method: http.MethodPost, path: "/v1/interests/unsubscribe", body: named},
		{method: http.MethodGet, path: "/v1/interests/" + session},
		{method: http.MethodDelete, path: "/v1/interests/" + session},
		{method: http.MethodPost, path: sendRoute, body: named},
		{method: http.MethodPost, path: publishRoute, body: named},
		{method: http.MethodPost, path: "/v1/roles/set", body: named},
		{method: http.MethodGet, path: "/v1/roles/" + role},
		{method: http.MethodGet, path: "/v1/sessions"},
		{method: http.MethodDelete, path: "/v1/sessions/" + session},
		{method: http.MethodPost, path: "/v1/sessions/" + session + "/edge-check", body: named},
		{method: http.MethodGet, path: relaySocketPath(session), socket: true},
		{method: http.MethodGet, path: "/v1/sessions/" + session + "/successors"},
		{method: http.MethodGet, path: "/v1/registry/" + session},
		{method: http.MethodGet, path: "/v1/legion/agents"},
		{method: http.MethodGet, path: "/v1/legion/agents/sessions/" + session},
		{method: http.MethodGet, path: "/v1/legion/agents/roles/" + role},
		{method: http.MethodGet, path: "/v1/legion/projects/" + project},
		{method: http.MethodGet, path: "/v1"},
		{method: http.MethodGet, path: "/v1/never-served-" + id.New()},
		{method: http.MethodGet, path: "/metrics"},
		{method: http.MethodPost, path: "/webhook/github", body: named},
		{method: http.MethodPost, path: "/webhook/slack", body: named},
		{method: http.MethodPost, path: "/v1/oauth/token", body: named},
		{method: http.MethodPost, path: "/v1/oauth/device_authorization", body: named},
		{method: http.MethodGet, path: "/v1/project-repositories"},
		{method: http.MethodGet, path: "/v1/secrets/example-secret"},
	}
}

// edgeAgentPresented is one credential a caller presents: its name, the header it puts on a
// request of method to url, and whether it is in an agent token's form, so the edge asks Dispatch
// about it.
type edgeAgentPresented struct {
	name   string
	header func(t *testing.T, method, url string) http.Header
	asks   bool
}

// TestEdgeAgentTokenRefusesEveryRouteWithoutAnAcceptedToken is the route inventory of plan task
// a-edge, R1 over the class of routes: an edge started from its settings, forwarding to a
// recording stand-in of the shared listener, is sent every route of edgeAgentInventory with each
// credential that is no agent token Dispatch accepts now: none, a malformed bearer, an unknown
// dsp_ token, a revoked one, a read-only one, one whose answer lists no project, a broker DPoP
// token, the shared listener token, an OIDC identity token, and the edge's own hop token. Each is
// refused 401 with the body every unknown credential gets, which names no session and no project;
// while Dispatch does not answer, a credential in an agent token's form is refused 503 with
// Retry-After instead, and every other still 401. Nothing is forwarded to the upstream, and the
// hub admits no connection of the edge's, so nothing is published and no record written. The
// health routes answer every credential naming no session and no project. The controls: the
// accepted token's GET /v1/sessions reaches the upstream, and its socket opens and the hub admits
// its connection, so a forward or a connection the refusals made would be seen.
func TestEdgeAgentTokenRefusesEveryRouteWithoutAnAcceptedToken(t *testing.T) {
	t.Parallel()
	const (
		project = "PINV"
		session = "ses_edge_inventory"
		role    = "PINV.legion-pinv-reviewer"
	)
	stack := startEdgeAgentStack(t, edgeAgentStackOptions{noShared: true})
	edge := stack.edges[edgeAgentMachineA]
	origin := "http://127.0.0.1:" + strconv.Itoa(edge.port)

	accepted := newEdgeAgentCredential(t, "ada", "tok-inventory-live", project)
	unknown := newEdgeAgentCredential(t, "ada", "tok-inventory-unknown", project)
	revoked := newEdgeAgentCredential(t, "ada", "tok-inventory-revoked", project)
	readOnly := newEdgeAgentCredential(t, "ada", "tok-inventory-read", project)
	noProject := newEdgeAgentCredential(t, "ada", "tok-inventory-none")
	stack.dispatch.live(t, accepted)
	stack.dispatch.live(t, revoked)
	stack.dispatch.revoke(revoked)
	stack.dispatch.readOnly(t, readOnly)
	stack.dispatch.live(t, noProject)

	broker := ciphertokentest.NewCaller(t)
	identityToken := stack.hop.issuer.Mint(t, stack.hop.key, stack.hop.issuer.Claims(listenerListedSubject, listenerTestAudience))
	hopToken := stack.hop.token(t, edgeAgentAccount(edgeAgentMachineA))
	bearerOf := func(token string) func(*testing.T, string, string) http.Header {
		return func(*testing.T, string, string) http.Header { return bearer(token) }
	}
	presented := []edgeAgentPresented{
		{name: "no credential", header: func(*testing.T, string, string) http.Header { return http.Header{} }},
		{name: "a malformed bearer", header: bearerOf("not-an-agent-token")},
		{name: "an unknown agent token", header: bearerOf(unknown.token), asks: true},
		{name: "a revoked agent token", header: bearerOf(revoked.token), asks: true},
		{name: "a read-only agent token", header: bearerOf(readOnly.token), asks: true},
		{name: "an agent token whose answer lists no project", header: bearerOf(noProject.token), asks: true},
		{name: "a broker DPoP token", header: func(t *testing.T, method, url string) http.Header {
			signed := broker.Signed(t, method, url, "broker-access-token-of-"+session)
			return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
		}},
		{name: "the shared listener token", header: bearerOf(listenerTestToken)},
		{name: "an OIDC identity token", header: bearerOf(identityToken)},
		{name: "the edge's own hop token", header: bearerOf(hopToken)},
	}
	names := []string{session, project, role}
	began := time.Now()

	// The inventory is the edge's own routes: newEdgeMux tells its seam each pattern it registers,
	// and each must be the pattern some route of the inventory reaches, so a route the edge adds
	// later fails here until a row covers it.
	t.Run("the inventory reaches every route the edge registers", func(t *testing.T) {
		var registered []string
		mux := newEdgeMux(http.NotFoundHandler(), http.NotFoundHandler(), func(pattern string) { registered = append(registered, pattern) })
		reached := map[string]bool{}
		for _, route := range edgeAgentInventory(session, role, project) {
			_, pattern := mux.Handler(httptest.NewRequest(route.method, route.path, nil))
			reached[pattern] = true
		}
		for _, path := range edgeAgentHealthRoutes {
			_, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, path, nil))
			reached[pattern] = true
		}
		if len(registered) == 0 {
			t.Fatal("newEdgeMux told its seam no pattern")
		}
		for _, pattern := range registered {
			if !reached[pattern] {
				t.Errorf("the edge registers %q, which no route of edgeAgentInventory reaches: add a row for it", pattern)
			}
		}
	})

	// send sends route with credential and answers the status, the Retry-After and the body: for
	// the socket, the upgrade's answer.
	send := func(t *testing.T, client *edgeAgentClient, route edgeAgentRoute, credential edgeAgentPresented) (int, string, string) {
		t.Helper()
		header := credential.header(t, route.method, origin+route.path)
		if route.socket {
			socket, response, err := client.dial(t, edge.port, header, session)
			if err == nil {
				socket.close()
				t.Errorf("%s with %s: the edge opened the relay socket", route, credential.name)
				return http.StatusSwitchingProtocols, "", ""
			}
			if response == nil {
				t.Fatalf("%s with %s: the upgrade got no answer: %v", route, credential.name, err)
			}
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			return response.StatusCode, response.Header.Get("Retry-After"), string(body)
		}
		status, answered, body := client.call(t, edge.port, route.method, route.path, route.body, header)
		return status, answered.Get("Retry-After"), body
	}

	t.Run("dispatch answering", func(t *testing.T) {
		for _, route := range edgeAgentInventory(session, role, project) {
			client := newEdgeAgentClient()
			for _, credential := range presented {
				asked := route.String() + " with " + credential.name
				status, _, body := send(t, client, route, credential)
				requireUnknownCredential(t, status, body, asked)
				requireMentionsNone(t, body, asked, names...)
			}
		}
	})

	t.Run("dispatch not answering", func(t *testing.T) {
		stack.dispatch.setDown(true)
		defer stack.dispatch.setDown(false)
		withAccepted := append([]edgeAgentPresented{{name: "the accepted agent token", header: bearerOf(accepted.token), asks: true}}, presented...)
		for _, route := range edgeAgentInventory(session, role, project) {
			client := newEdgeAgentClient()
			for _, credential := range withAccepted {
				asked := route.String() + " with " + credential.name + " while Dispatch does not answer"
				status, retryAfter, body := send(t, client, route, credential)
				if credential.asks {
					if status != http.StatusServiceUnavailable || retryAfter == "" {
						t.Errorf("%s: answered %d (Retry-After %q) %s, want 503 with a Retry-After", asked, status, retryAfter, strings.TrimSpace(body))
					}
				} else {
					requireUnknownCredential(t, status, body, asked)
				}
				requireMentionsNone(t, body, asked, names...)
			}
		}
	})

	t.Run("health routes", func(t *testing.T) {
		client := newEdgeAgentClient()
		for _, path := range edgeAgentHealthRoutes {
			for _, credential := range presented {
				asked := "GET " + path + " with " + credential.name
				status, _, body := client.call(t, edge.port, http.MethodGet, path, "", credential.header(t, http.MethodGet, origin+path))
				if status == http.StatusUnauthorized {
					t.Errorf("%s: answered 401 %s; a health route needs no credential", asked, strings.TrimSpace(body))
				}
				requireMentionsNone(t, body, asked, names...)
			}
		}
	})

	for _, forward := range stack.upstream.received(began) {
		t.Errorf("the edge forwarded %s %s to the shared listener on a credential it must refuse (its agent token header: %s)",
			forward.method, forward.path, stack.dispatch.nameOf(forward.agentToken))
	}
	if users := stack.hub.edgeUsersOfAnySession(t, "all"); len(users) > 0 {
		t.Errorf("the hub admitted connections of the edge on credentials it must refuse: %q", users)
	}

	// The controls: an accepted token's request is forwarded and its socket's connection admitted.
	controlFrom := time.Now()
	client := newEdgeAgentClient()
	if status, _, body := client.call(t, edge.port, http.MethodGet, "/v1/sessions", "", bearer(accepted.token)); status != http.StatusOK {
		t.Fatalf("control: GET /v1/sessions with the accepted token %s was answered %d %s, want the upstream's 200", accepted.id, status, body)
	}
	if forwarded := stack.upstream.carrying(controlFrom, accepted.token); len(forwarded) != 1 || forwarded[0].path != "/v1/sessions" {
		t.Fatalf("control: the upstream received %d requests carrying the accepted token %s, want its GET /v1/sessions once", len(forwarded), accepted.id)
	}
	socket := client.open(t, edge.port, accepted, session)
	defer socket.close()
	testwait.Until(t, "the hub to admit the edge's connection for session "+session+" with the accepted token "+accepted.id, func() ([]string, bool) {
		users := stack.hub.edgeUsersOfAnySession(t, "open")
		return users, len(users) > 0
	})
}
