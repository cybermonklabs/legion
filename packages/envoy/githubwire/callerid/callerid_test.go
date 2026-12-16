package callerid_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// audience is the audience every token here is minted for and every verifier holds a token to.
const audience = "github-gateway"

// client is a client of its own for each test's verifier: an httptest server's Close closes the
// idle connections of http.DefaultTransport, which a test beside it may be using
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
func client(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

// projected is the claims of a pod's projected ServiceAccount token from issuer: its subject, the
// audience, an iat a minute ago and an exp an hour after it, as the kubelet asks for one of 3,600
// seconds, and the kubernetes.io claim naming the pod.
func projected(issuer *oidctest.Issuer, subject, pod string) map[string]any {
	claims := issuer.Claims(subject, audience)
	issued := time.Now().Add(-time.Minute)
	claims["iat"] = issued.Unix()
	claims["exp"] = issued.Add(time.Hour).Unix()
	claims["kubernetes.io"] = map[string]any{
		"namespace":      "dispatch",
		"pod":            map[string]any{"name": pod, "uid": "00000000-0000-0000-0000-000000000001"},
		"serviceaccount": map[string]any{"name": "envoy-broker", "uid": "00000000-0000-0000-0000-000000000002"},
	}
	return claims
}

// verifier is a verifier of issuer for audience, failing t when it cannot be made.
func verifier(t *testing.T, issuer *oidctest.Issuer) *callerid.Verifier {
	t.Helper()
	v, err := callerid.NewVerifier(t.Context(), callerid.Config{Issuer: issuer.URL(), Audience: audience, Client: client(t)})
	if err != nil {
		t.Fatalf("NewVerifier(%s): %v", issuer.URL(), err)
	}
	return v
}

// TestAProjectedTokenNamesItsServiceAccount: a projected token of the issuer, for the audience,
// names the workload its subject names, the pod its kubernetes.io claim names, and the issuer that
// signed it; Name is the namespace and the ServiceAccount.
func TestAProjectedTokenNamesItsServiceAccount(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "key-1")
	token := issuer.Mint(t, key, projected(issuer, "system:serviceaccount:dispatch:envoy-broker", "envoy-broker-abc"))
	caller, err := verifier(t, issuer).Verify(t.Context(), token)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	want := callerid.Caller{Issuer: issuer.URL(), Namespace: "dispatch", ServiceAccount: "envoy-broker", Pod: "envoy-broker-abc"}
	if caller != want {
		t.Fatalf("Verify = %+v; want %+v", caller, want)
	}
	if got := caller.Name(); got != "dispatch/envoy-broker" {
		t.Fatalf("Name() = %q; want dispatch/envoy-broker", got)
	}
	// A token whose kubernetes.io claim names no pod names none.
	claims := projected(issuer, "system:serviceaccount:dispatch:envoy-broker", "")
	delete(claims, "kubernetes.io")
	caller, err = verifier(t, issuer).Verify(t.Context(), issuer.Mint(t, key, claims))
	if err != nil || caller.Pod != "" || caller.Name() != "dispatch/envoy-broker" {
		t.Fatalf("Verify(a token naming no pod) = %+v, %v; want dispatch/envoy-broker and no pod", caller, err)
	}
}

// none is claims as a token signed with the "none" algorithm: a header that names it, the claims,
// and no signature.
func none(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
}

// TestVerifyRefuses: Verify refuses, wrapping ErrRefused and not ErrNoCredential, a token for
// another audience, one that has expired, one whose life from iat to exp is longer than an hour,
// one whose subject is no ServiceAccount's, one signed by a key the issuer does not publish, one
// signed with no algorithm at all, one from another issuer, and text that is no token.
func TestVerifyRefuses(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "key-1")
	unpublished := oidctest.NewKey(t, "key-2")
	const subject = "system:serviceaccount:dispatch:envoy-broker"
	v := verifier(t, issuer)
	for _, row := range []struct {
		name  string
		token func() string
	}{
		{"another audience", func() string {
			claims := projected(issuer, subject, "pod")
			claims["aud"] = []string{"another-service"}
			return issuer.Mint(t, key, claims)
		}},
		{"expired", func() string {
			claims := projected(issuer, subject, "pod")
			issued := time.Now().Add(-2 * time.Hour)
			claims["iat"], claims["exp"] = issued.Unix(), issued.Add(time.Hour).Unix()
			return issuer.Mint(t, key, claims)
		}},
		{"an iat 3,601 seconds before its exp", func() string {
			claims := projected(issuer, subject, "pod")
			issued := time.Now().Add(-time.Minute)
			claims["iat"], claims["exp"] = issued.Unix(), issued.Add(3601*time.Second).Unix()
			return issuer.Mint(t, key, claims)
		}},
		{"no iat", func() string {
			claims := projected(issuer, subject, "pod")
			delete(claims, "iat")
			return issuer.Mint(t, key, claims)
		}},
		{"a person's subject", func() string { return issuer.Mint(t, key, projected(issuer, "user:alice", "pod")) }},
		{"a subject of no ServiceAccount", func() string {
			return issuer.Mint(t, key, projected(issuer, "system:serviceaccount:dispatch", "pod"))
		}},
		{"a subject of an empty ServiceAccount", func() string {
			return issuer.Mint(t, key, projected(issuer, "system:serviceaccount:dispatch:", "pod"))
		}},
		{"a subject of too many parts", func() string {
			return issuer.Mint(t, key, projected(issuer, "system:serviceaccount:dispatch:envoy-broker:extra", "pod"))
		}},
		{"a key the issuer does not publish", func() string { return issuer.Mint(t, unpublished, projected(issuer, subject, "pod")) }},
		{"the none algorithm", func() string { return none(t, projected(issuer, subject, "pod")) }},
		{"another issuer", func() string {
			claims := projected(issuer, subject, "pod")
			claims["iss"] = "https://issuer.example"
			return issuer.Mint(t, key, claims)
		}},
		{"no token", func() string { return "not-a-token" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller, err := v.Verify(t.Context(), row.token())
			if !errors.Is(err, callerid.ErrRefused) || errors.Is(err, callerid.ErrNoCredential) || caller != (callerid.Caller{}) {
				t.Fatalf("Verify = %+v, %v; want no caller and an error wrapping ErrRefused alone", caller, err)
			}
		})
	}
}

// TestNoBearerIsNoCredential: Bearer reads the token of an Authorization header of the Bearer
// scheme alone, and Verify of no token is no credential, never a refusal of one.
func TestNoBearerIsNoCredential(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		values []string
		want   string
		ok     bool
	}{
		{"a bearer token", []string{"Bearer the-token"}, "the-token", true},
		{"the scheme in lower case", []string{"bearer the-token"}, "the-token", true},
		{"no Authorization", nil, "", false},
		{"the token scheme", []string{"token the-token"}, "", false},
		{"the Basic scheme", []string{"Basic dXNlcjpwYXNz"}, "", false},
		{"the scheme alone", []string{"Bearer"}, "", false},
		{"the scheme and a space", []string{"Bearer "}, "", false},
		{"two tokens", []string{"Bearer one two"}, "", false},
		{"two headers", []string{"Bearer one", "Bearer two"}, "", false},
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://gateway.example/repos/acme/widgets", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range row.values {
			r.Header.Add("Authorization", value)
		}
		if got, ok := callerid.Bearer(r); got != row.want || ok != row.ok {
			t.Errorf("%s: Bearer = %q, %v; want %q, %v", row.name, got, ok, row.want, row.ok)
		}
	}
	issuer := oidctest.New(t)
	issuer.PublishKey(t, "key-1")
	v := verifier(t, issuer)
	for name, verify := range map[string]func(context.Context, string) (callerid.Caller, error){
		"Verifier": v.Verify, "Verifiers": callerid.Verifiers{v}.Verify,
	} {
		if _, err := verify(t.Context(), ""); !errors.Is(err, callerid.ErrNoCredential) || errors.Is(err, callerid.ErrRefused) {
			t.Errorf("%s.Verify(\"\") = %v; want an error wrapping ErrNoCredential alone", name, err)
		}
	}
}

// TestVerifiersPickTheTokensIssuer: Verifiers hands a token to the verifier of the issuer its
// unverified iss names, so a token of the second of two issuers verifies and names that issuer; a
// token whose iss names neither is refused, and so is one whose iss names the second issuer but
// which the first issuer's key signed.
func TestVerifiersPickTheTokensIssuer(t *testing.T) {
	t.Parallel()
	first, second := oidctest.New(t), oidctest.New(t)
	firstKey, secondKey := first.PublishKey(t, "first-key"), second.PublishKey(t, "second-key")
	vs := callerid.Verifiers{verifier(t, first), verifier(t, second)}
	const subject = "system:serviceaccount:dispatch:envoy-broker"

	caller, err := vs.Verify(t.Context(), second.Mint(t, secondKey, projected(second, subject, "pod-2")))
	if err != nil || caller.Issuer != second.URL() || caller.Name() != "dispatch/envoy-broker" || caller.Pod != "pod-2" {
		t.Fatalf("Verify(a token of the second issuer) = %+v, %v; want dispatch/envoy-broker of %s", caller, err, second.URL())
	}
	elsewhere := projected(first, subject, "pod")
	elsewhere["iss"] = "https://issuer.example"
	if caller, err := vs.Verify(t.Context(), first.Mint(t, firstKey, elsewhere)); !errors.Is(err, callerid.ErrRefused) || caller != (callerid.Caller{}) {
		t.Fatalf("Verify(a token of an issuer neither verifier holds) = %+v, %v; want ErrRefused", caller, err)
	}
	crossed := projected(second, subject, "pod")
	if caller, err := vs.Verify(t.Context(), first.Mint(t, firstKey, crossed)); !errors.Is(err, callerid.ErrRefused) || caller != (callerid.Caller{}) {
		t.Fatalf("Verify(a token naming the second issuer, signed by the first's key) = %+v, %v; want ErrRefused", caller, err)
	}
	if caller, err := vs.Verify(t.Context(), "not-a-token"); !errors.Is(err, callerid.ErrRefused) || caller != (callerid.Caller{}) {
		t.Fatalf("Verify(no token) = %+v, %v; want ErrRefused", caller, err)
	}
}
