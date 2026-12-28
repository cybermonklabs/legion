// cmd/cipherd/airlock_mint_live_test.go
// A row against the REAL compiled broker: a session's release of a github-app name behind the
// airlock mints nothing to learn its slots, and the grant costs GitHub one token for the broker's
// pod - the proxy's mint at its first call, or, for a profile whose provider check must mint, the
// release's check token, which the release hands its own pod's proxy as the grant's first value
// generation there. The row counts the token requests and revokes at a GitHub stand-in and reads
// the call at the stand-in service the proxy forwards it to.
package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBinaryReleasesAnAirlockNameWithoutMintingIt: the compiled broker serves two github-app
// profiles of one App behind the airlock's kind, with an upstream the kind allows GET under /v1/
// on. For each, the pod's release hands the session its placeholder, and then two calls through
// the broker's proxy reach the upstream with a token GitHub minted, which is still live at GitHub
// afterwards.
//
//   - AIRLOCK_APP_READ, a bare token of acme-org: the App's installations listing answers the
//     release's provider check, so the release sends GitHub no token request, and the proxy's first
//     call one; the second call none.
//   - AIRLOCK_APP_PROOFS, a bare token of acme-org/proofs alone: GitHub says whether the
//     installation reaches that repository only to a token request, so the release's check mints
//     one, and hands it to the proxy of its own pod; the calls send none.
//
// Each grant costs one token request and no revoke. The negative control is readRelease's mint and
// discard restored, applied to the binary this row builds (GOFLAGS=-overlay): each release then
// mints a token of its own and gives it back, and the proxy mints another, so each grant counts
// two token requests and the row fails.
func TestTheBinaryReleasesAnAirlockNameWithoutMintingIt(t *testing.T) {
	t.Parallel()
	const boundHost = "mint.airlock.test"
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	// Repositories, by bare name, for the conversion's gate: it samples what each converted
	// profile's account holds, and an account with none is a population it could not read.
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations:  map[string]int64{"acme-org": 7},
		Repositories:   map[string][]string{"acme-org": {"widgets", "proofs"}},
		DistinctTokens: true,
	}).Answer)
	counts := func() (tokens, revokes int) {
		for _, seen := range github.Requests() {
			switch {
			case seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens"):
				tokens++
			case seen.Method == http.MethodDelete && seen.Path == "/installation/token":
				revokes++
			}
		}
		return tokens, revokes
	}
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{boundHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(upstream.Close)
	r := startAirlockRereadWith(t, airlockRereadExtras{
		secrets:  []string{rereadAppSecret(t, policytest.TypeValue(policy.TypeGitHubApp))},
		env:      []string{"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(), gateOwnerTableEnv(t, map[string]string{"AIRLOCK_APP": ada})},
		upstream: upstream,
		apps:     []string{"AIRLOCK_APP"},
	}, []string{boundHost},
		`{"name": "AIRLOCK_APP_READ", "source": "AIRLOCK_APP",
		"github": {"accounts": ["acme-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
		`{"name": "AIRLOCK_APP_PROOFS", "source": "AIRLOCK_APP",
		"github": {"accounts": ["acme-org"], "repositories": ["acme-org/proofs"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)

	for _, row := range []struct {
		name string
		// releaseMints is the token requests the release itself sends: its check's, or none.
		releaseMints int
	}{
		{name: "AIRLOCK_APP_READ"},
		{name: "AIRLOCK_APP_PROOFS", releaseMints: 1},
	} {
		tokensBefore, revokesBefore := counts()
		g := r.grant(row.name)
		if tokens, revokes := counts(); tokens-tokensBefore != row.releaseMints || revokes != revokesBefore {
			t.Fatalf("%s: the pod's release sent GitHub %d token requests and %d revokes; want %d and none", row.name, tokens-tokensBefore, revokes-revokesBefore, row.releaseMints)
		}
		sent := len(upstream.Requests())
		for _, path := range []string{"/v1/first", "/v1/second"} {
			answer, body, _ := cacheCall(t, g, boundHost, path)
			if answer.StatusCode != http.StatusOK || answer.Header.Get("Cipher-Proxy-Forwarded") != "true" {
				t.Fatalf("%s: GET %s through the proxy = %d, Cipher-Proxy-Forwarded %q (%s); want the service's 200", row.name, path, answer.StatusCode, answer.Header.Get("Cipher-Proxy-Forwarded"), body)
			}
		}
		if tokens, revokes := counts(); tokens-tokensBefore != 1 || revokes != revokesBefore {
			t.Fatalf("%s: the release and two calls sent GitHub %d token requests and %d revokes; want one and none", row.name, tokens-tokensBefore, revokes-revokesBefore)
		}
		seen := upstream.Requests()[sent:]
		if len(seen) != 2 || authorizationOf(seen) != seen[1].Header.Get("Authorization") || strings.Contains(authorizationOf(seen), g.placeholder) {
			t.Fatalf("%s: the service was sent %d calls; want the two, each carrying the one token the proxy swapped in for the placeholder", row.name, len(seen))
		}
		read, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, github.URL()+"/repos/acme-org/proofs", nil)
		if err != nil {
			t.Fatal(err)
		}
		read.Header.Set("Authorization", authorizationOf(seen))
		answer, err := http.DefaultClient.Do(read)
		if err != nil {
			t.Fatalf("%s: read a repository at GitHub with the proxy's token: %v", row.name, err)
		}
		_ = answer.Body.Close()
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("%s: GitHub answered a read with the token the proxy swapped in %d; want 200, a token it minted and nobody revoked", row.name, answer.StatusCode)
		}
	}
}
