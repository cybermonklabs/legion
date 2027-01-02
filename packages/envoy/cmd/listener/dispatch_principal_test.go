package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/rolefront"
)

func TestAPIAuthCarriesTheVerifiedPrincipalOfAnIdentityTokenAndOfNoOtherCredential(t *testing.T) {
	t.Parallel()
	cluster := newClusterIssuer(t)
	google := newGoogleStandIn(t, listenerGoogleAccount)
	var principal string
	var reached bool
	recording := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, reached = verifiedPrincipal(r), true
		w.WriteHeader(http.StatusNoContent)
	})
	closed := apiAuth(listenerAPIAuth{token: "expected-token", verifier: cluster.verifier, google: google.identities, logger: logging.NewWithWriter("test-machine", &logtest.Buffer{})}, recording)
	open := apiAuth(listenerAPIAuth{logger: logging.NewWithWriter("test-machine", &logtest.Buffer{})}, recording)
	for _, tc := range []struct {
		name      string
		handler   http.Handler
		authorize string
		want      string
	}{
		{"a projected service-account token proves its subject", closed, "Bearer " + cluster.token(t, listenerListedSubject), listenerListedSubject},
		{"a Google identity token proves its account, in lower case", closed, "Bearer " + google.token(t, strings.ToUpper(listenerGoogleAccount), true, listenerGoogleAudience), listenerGoogleAccount},
		{"the shared token proves nobody", closed, "Bearer expected-token", ""},
		{"no credential proves nobody", open, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal, reached = "unset", false
			recorder := httptest.NewRecorder()
			tc.handler.ServeHTTP(recorder, bearerRequest("/v1/sessions", tc.authorize))
			if !reached || recorder.Code != http.StatusNoContent || principal != tc.want {
				t.Fatalf("status %d, reached %t, principal %q; want 204 carrying %q", recorder.Code, reached, principal, tc.want)
			}
		})
	}
}

func TestTheDispatchPrincipalIsReadAtStartAndOneNoCredentialCouldProveRefusesIt(t *testing.T) {
	t.Parallel()
	const issuer = "https://container.googleapis.com/v1/projects/example/locations/us-central1/clusters/example"
	const subject = "system:serviceaccount:dispatch:example-dispatch"
	enforced := enforcedListenerFront(t)
	for _, tc := range []struct {
		name      string
		value     string
		front     rolefront.Front
		issuer    string
		accounts  []string
		google    []string
		want      string
		wantError string
	}{
		{name: "unset names nobody", issuer: issuer},
		{name: "a listed subject", value: " " + subject + " ", issuer: issuer, accounts: []string{subject, listenerListedSubject}, want: subject},
		{name: "a subject beside a verifier that admits every subject", value: subject, issuer: issuer, want: subject},
		{name: "a Google address, compared in lower case", value: strings.ToUpper(listenerGoogleAccount), google: []string{listenerGoogleAccount}, want: listenerGoogleAccount},
		{name: "a subject with no verifier", value: subject, wantError: "ENVOY_OIDC_ISSUER"},
		{name: "a subject the account list leaves out", value: subject, issuer: issuer, accounts: []string{listenerListedSubject}, wantError: "ENVOY_OIDC_ACCOUNTS"},
		{name: "an address with no Google pair", value: listenerGoogleAccount, issuer: issuer, wantError: "ENVOY_OIDC_GOOGLE_AUDIENCE"},
		{name: "an address the Google list leaves out", value: listenerGoogleOtherEmail, google: []string{listenerGoogleAccount}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS"},
		{name: "a bare name", value: "dispatch", issuer: issuer, wantError: `"dispatch"`},
		{name: "a subject with no name", value: "system:serviceaccount:dispatch:", issuer: issuer, wantError: `"system:serviceaccount:dispatch:"`},
		{name: "a subject with a third part", value: "system:serviceaccount:dispatch:a:b", issuer: issuer, wantError: `"system:serviceaccount:dispatch:a:b"`},
		{name: "two principals", value: subject + " " + listenerListedSubject, issuer: issuer, wantError: "ENVOY_DISPATCH_PRINCIPAL"},
		{name: "enforce: a subject with no verifier, which decides nothing", value: subject, front: enforced, want: subject},
		{name: "enforce: a subject the account list leaves out, which decides nothing", value: subject, front: enforced, issuer: issuer, accounts: []string{listenerListedSubject}, want: subject},
		{name: "enforce: an address with no Google account list, which decides nothing", value: strings.ToUpper(listenerGoogleAccount), front: enforced, want: listenerGoogleAccount},
		{name: "enforce: an address the Google list leaves out, which decides nothing", value: listenerGoogleOtherEmail, front: enforced, google: []string{listenerGoogleAccount}, want: listenerGoogleOtherEmail},
		{name: "enforce: a bare name is still refused", value: "dispatch", front: enforced, issuer: issuer, wantError: `"dispatch"`},
		{name: "enforce: two principals are still refused", value: subject + " " + listenerListedSubject, front: enforced, issuer: issuer, wantError: "ENVOY_DISPATCH_PRINCIPAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveListenerDispatchPrincipal(func(key string) string {
				if key == "ENVOY_DISPATCH_PRINCIPAL" {
					return tc.value
				}
				return ""
			}, tc.front, tc.issuer, tc.accounts, tc.google)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || !strings.Contains(err.Error(), "ENVOY_DISPATCH_PRINCIPAL") {
					t.Fatalf("ENVOY_DISPATCH_PRINCIPAL=%q: %q, %v; want a refusal naming the setting and %s", tc.value, got, err, tc.wantError)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ENVOY_DISPATCH_PRINCIPAL=%q: %q, %v; want %q", tc.value, got, err, tc.want)
			}
		})
	}
}
