package ciphertoken_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestARequestProofHoldsForItsOwnMethodAndURLAlone(t *testing.T) {
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	const target = "http://daemon.example:8080/legion/v1/plans/register"
	sign := func(method, url, ath string) string {
		proof, err := ciphertest.SignDPoP(key, method, url, "", ath)
		if err != nil {
			t.Fatal(err)
		}
		return proof
	}
	cases := []struct{ name, proof, target, claim string }{
		{"its own request", sign("POST", target, ""), target, ""},
		{"the scheme's own port written out", sign("POST", "http://daemon.example/x", ""), "http://DAEMON.example:80/x", ""},
		{"another method", sign("GET", target, ""), target, "htm"},
		{"another path", sign("POST", "http://daemon.example:8080/legion/v1/roots/close", ""), target, "htu"},
		{"another port", sign("POST", "http://daemon.example:8081/legion/v1/plans/register", ""), target, "htu"},
		{"another scheme", sign("POST", "https://daemon.example:8080/legion/v1/plans/register", ""), target, "htu"},
		{"a query", sign("POST", target+"?a=b", ""), target, "htu"},
		{"the proof of an access token", sign("POST", target, "aGFzaA"), target, "ath"},
		{"no proof", "", target, "jws"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read, err := ciphertoken.ReadRequestProof(tc.proof, "POST", tc.target)
			if tc.claim == "" {
				if err != nil || read.Thumbprint != thumbprint || read.ID == "" || read.IssuedAt.IsZero() {
					t.Fatalf("read %+v, %v; want the key %s, an ID and a time", read, err, thumbprint)
				}
				return
			}
			var claim *ciphertoken.ProofClaimError
			if !errors.As(err, &claim) || claim.Claim != tc.claim {
				t.Fatalf("the proof was answered %v; want the claim %s refused", err, tc.claim)
			}
		})
	}
}
