package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc/idtoken"
)

// The service-token boot lines name each issuer of DISPATCH_OIDC_ISSUER through redact.URL: an
// issuer holding a made-up token in its query, its fragment or, percent-encoded, its path prints
// none of it. oidc.IssuerRefusal refuses the first two at boot; the line holds whatever it is
// given. A plain issuer is named as written, and each named issuer has a line of its own that
// carries its name.
func TestTheServiceTokenBootLineNamesNoCredentialOfTheIssuer(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	const token = "madeUpIssuerToken0123456789"
	for shape, issuer := range map[string]string{
		"a token in the query":         "https://oidc.example/id/CLUSTER?token=" + token,
		"a token in the fragment":      "https://oidc.example/id/CLUSTER#" + token,
		"an encoded token in the path": "https://oidc.example/id/%6D" + token,
	} {
		t.Run(shape, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			logServiceTokens(bootConfig{OIDCIssuers: []idtoken.NamedIssuer{{URL: issuer}}, OIDCAudience: "dispatch"})
			if strings.Contains(logged.String(), token[:10]) || !strings.Contains(logged.String(), "audience=dispatch") {
				t.Fatalf("the boot line %q holds part of the issuer's token, or not the audience", logged.String())
			}
		})
	}
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	logServiceTokens(bootConfig{OIDCIssuers: []idtoken.NamedIssuer{{URL: "https://oidc.example/id/CLUSTER"}}, OIDCAudience: "dispatch"})
	if !strings.Contains(logged.String(), "issuer=https://oidc.example/id/CLUSTER") {
		t.Errorf("a plain issuer is not named as written: %q", logged.String())
	}
	var named logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&named, nil))
	logServiceTokens(bootConfig{OIDCIssuers: []idtoken.NamedIssuer{{Name: "cipher", URL: "https://oidc.example/id/CIPHER"}, {Name: "dispatch", URL: "https://oidc.example/id/DISPATCH"}}, OIDCAudience: "dispatch"})
	lines := strings.Split(strings.TrimSpace(named.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "name=cipher issuer=https://oidc.example/id/CIPHER") || !strings.Contains(lines[1], "name=dispatch issuer=https://oidc.example/id/DISPATCH") {
		t.Errorf("two named issuers are not one line each, naming each by its name and URL: %q", named.String())
	}
}
