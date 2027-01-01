package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func unreadableGitHubBases(host string) map[string]string {
	const token = "madeUpGitHubToken0123"
	at := "@"
	return map[string]string{
		"an unencoded % in the user info": "https://ghuser:" + token + "%zz" + at + host + "/api/v3",
		"a space in the user info":        "https://ghuser:" + token + " x" + at + host + "/api/v3",
		"no scheme":                       "ghuser:" + token + at + host + "/api/v3",
		"a host read as the scheme":       "ghe.invalid:" + token + at + host,
	}
}

func TestGitHubAPIBaseRefusesAValueThatIsNoHTTPURL(t *testing.T) {
	t.Parallel()
	const shape = "(expected an absolute http(s) URL with a host)"
	for name, base := range unreadableGitHubBases("ghe.invalid") {
		t.Run(name, func(t *testing.T) {
			_, err := resolveBootConfig(envGetter(signInEnvironment(map[string]string{"DISPATCH_GITHUB_API_BASE": base})))
			if err == nil || !strings.HasPrefix(err.Error(), `DISPATCH_GITHUB_API_BASE="`) || !strings.Contains(err.Error(), shape) {
				t.Errorf("resolveBootConfig = %v, want the shape refusal of DISPATCH_GITHUB_API_BASE", err)
			} else if strings.Contains(err.Error(), "madeUpGitHub") {
				t.Errorf("the boot refusal %q holds part of the token", err)
			}
			var out bytes.Buffer
			code := redeliverWebhooks(t.Context(), []string{"--since", "1h"}, envGetter(map[string]string{
				"DATABASE_URL":             "postgres://dispatch@127.0.0.1:1/nonexistent",
				"DISPATCH_GITHUB_API_BASE": base,
			}), &out, nil)
			if code != 2 || !strings.HasPrefix(out.String(), `redeliver-webhooks: DISPATCH_GITHUB_API_BASE="`) || !strings.Contains(out.String(), shape) {
				t.Errorf("redeliverWebhooks = %d, %q; want 2 and the shape refusal of DISPATCH_GITHUB_API_BASE", code, out.String())
			} else if strings.Contains(out.String(), "madeUpGitHub") {
				t.Errorf("the redeliver refusal %q holds part of the token", out.String())
			}
		})
	}
}

func TestNoGitHubAPIBaseThatBootsPutsACredentialInTheAppClientsError(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := &auth.AppConfig{ClientID: "Iv1.base", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	refused := testport.Refused(t)
	const token = "madeUpGitHubToken0123"
	at := "@"
	bases := unreadableGitHubBases(refused)
	bases["a user and password"] = "http://ghuser:" + token + at + refused + "/api/v3"
	bases["a token as the user"] = "http://" + token + at + refused + "/api/v3"
	bases["a token in the query"] = "http://" + refused + "/api/v3?access_token=" + token
	bases["a token in the fragment"] = "http://" + refused + "/api/v3#" + token
	clean := map[string]string{"a clean base": "http://" + refused, "a clean base with a path": "http://" + refused + "/api/v3"}
	for name, base := range clean {
		bases[name] = base
	}
	for name, base := range bases {
		if gitHubAPIBaseRefusal(base) != nil {
			if _, isClean := clean[name]; isClean {
				t.Errorf("%s (%s) is refused, want it to boot", name, base)
			}
			continue
		}
		client, err := githubapp.New(app, base)
		if err != nil || client == nil {
			t.Fatalf("githubapp.New(%s) = %v, %v", name, client, err)
		}
		_, err = client.Installation(t.Context(), "acme", "widgets")
		if err == nil {
			t.Fatalf("Installation with %s = nil error, want the refused port's", name)
		}
		if strings.Contains(err.Error(), "madeUpGitHub") {
			t.Errorf("%s boots, and the App client's error %q holds part of the token", name, err)
		}
	}
}
