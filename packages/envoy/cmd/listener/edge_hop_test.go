package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The shared listener holds ENVOY_AGENT_TOKEN_DISPATCH_URL to the rule the edge holds its own to
// (edgeOrigin): a value that is no http(s) origin refuses the start, naming the setting and never
// the value, which can hold a pasted credential, and an origin is taken as written. The control is
// the origin row: a resolver that refused every value would fail it.
func TestEdgeHopSettingsRefuseADispatchURLThatIsNoOrigin(t *testing.T) {
	t.Parallel()
	settings := func(dispatchURL string) func(string) string {
		values := map[string]string{
			edgeHopIssuerEnv:         "https://issuer.example",
			edgeHopAudienceEnv:       "envoy-edge-hop",
			edgeAccountsEnv:          "system:serviceaccount:example-ns:example-edge",
			agentTokenDispatchURLEnv: dispatchURL,
		}
		return func(name string) string { return values[name] }
	}
	for _, malformed := range []string{
		"dispatch.example",
		"ftp://dispatch.example",
		"https:///no-host",
		// Built at run time, so the source holds no URL with a credential in it.
		(&url.URL{Scheme: "https", User: url.UserPassword("user", "pasted-secret"), Host: "dispatch.example"}).String(),
		"https://dispatch.example/?token=pasted-secret",
		"https://dispatch.example/#pasted-secret",
	} {
		_, err := resolveEdgeHopSettings(settings(malformed))
		if err == nil {
			t.Errorf("%s=%q: the hop's settings were taken, want a refusal of the start", agentTokenDispatchURLEnv, malformed)
			continue
		}
		if text := err.Error(); !strings.Contains(text, agentTokenDispatchURLEnv) || strings.Contains(text, malformed) || strings.Contains(text, "pasted-secret") {
			t.Errorf("%s=%q: refused %q, want a refusal naming the setting and not its value", agentTokenDispatchURLEnv, malformed, text)
		}
	}
	got, err := resolveEdgeHopSettings(settings("https://dispatch.example"))
	if err != nil || got.dispatchURL != "https://dispatch.example" {
		t.Fatalf("%s=https://dispatch.example: settings %+v, error %v, want the origin taken", agentTokenDispatchURLEnv, got, err)
	}
}

// On a shared listener whose hop shares the issuer and the audience of its own ENVOY_OIDC_* pair,
// an in-house projected token of an account ENVOY_OIDC_ACCOUNTS lists and ENVOY_EDGE_ACCOUNTS does
// not is admitted by the listener's own branch alone: the hop's verifier is never asked about it,
// so it has not even read its issuer (Discovered), and no "edge hop token rejected" line is
// logged. The edge's own account's token still takes the hop: its verifier reads the issuer, and
// the token, with no agent token beside it, is refused 403, since an edge account only forwards.
func TestEdgeHopSharingTheListenersOwnPairVerifiesAnInHouseTokenOnce(t *testing.T) {
	t.Parallel()
	const edgeAccount = "system:serviceaccount:example-ns:example-edge"
	cluster := newClusterIssuer(t)
	if err := cluster.verifier.Discover(context.Background()); err != nil {
		t.Fatalf("read the cluster issuer's discovery document: %v", err)
	}
	hop := &edgeHop{verifier: oidc.NewLazyVerifier(cluster.issuer.URL(), listenerTestAudience), audience: listenerTestAudience, accounts: []string{edgeAccount}}
	var logged bytes.Buffer
	handler := apiAuth(listenerAPIAuth{verifier: cluster.verifier, accounts: []string{listenerListedSubject}, edgeHop: hop,
		logger: logging.NewWithWriter("test-machine", &logged)}, served)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, bearerRequest("/v1/sessions", "Bearer "+cluster.token(t, listenerListedSubject)))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("the in-house token of %s: status %d %s, want its own branch's admission", listenerListedSubject, recorder.Code, recorder.Body.String())
	}
	if hop.verifier.Discovered() {
		t.Errorf("the hop's verifier read its issuer for a token of %s, which %s does not list: the token was verified twice", listenerListedSubject, edgeAccountsEnv)
	}
	if strings.Contains(logged.String(), "listener: edge hop token rejected") {
		t.Errorf("the in-house token's admission logged a rejection by the hop:\n%s", logged.String())
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, bearerRequest("/v1/sessions", "Bearer "+cluster.token(t, edgeAccount)))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("control: the edge's own token with no agent token: status %d %s, want 403", recorder.Code, recorder.Body.String())
	}
	if !hop.verifier.Discovered() {
		t.Errorf("control: the edge's own token was refused without the hop's verifier")
	}
}
