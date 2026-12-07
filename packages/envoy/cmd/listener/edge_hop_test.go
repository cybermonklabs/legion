package main

import (
	"net/url"
	"strings"
	"testing"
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
