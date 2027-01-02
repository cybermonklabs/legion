package main

import (
	"strings"
	"testing"
)

func TestTheDispatchPrincipalIsReadAtStartAndOneNoCredentialCouldProveRefusesIt(t *testing.T) {
	t.Parallel()
	const issuer = "https://container.googleapis.com/v1/projects/example/locations/us-central1/clusters/example"
	const subject = "system:serviceaccount:dispatch:example-dispatch"
	for _, tc := range []struct {
		name      string
		value     string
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveListenerDispatchPrincipal(func(key string) string {
				if key == "ENVOY_DISPATCH_PRINCIPAL" {
					return tc.value
				}
				return ""
			}, tc.issuer, tc.accounts, tc.google)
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
