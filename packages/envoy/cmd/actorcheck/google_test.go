package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestRemoteVerifiesSignedIssuerAudienceAndAccountClaims(t *testing.T) {
	f := newCheckFixture(t)
	s := f.service(t, []string{remoteOrigin})
	s.remote = fixtureRemote([]string{remoteOrigin})
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "test-google-key")
	wrongKey := oidctest.NewKey(t, key.KeyID())
	verifier := oidc.NewWithKeys(oidc.GoogleIssuer, peerAudience, oidc.NewKeysAt(issuer.URL()+"/keys"))
	s.remote.verify = verifier.VerifyGoogleIdentity
	h := s.handler(true)
	now := time.Now()
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		key    *oidctest.Key
	}{
		{"wrong_signature", nil, wrongKey},
		{"expired", func(m map[string]any) { m["exp"] = now.Add(-time.Minute).Unix() }, key},
		{"wrong_issuer", func(m map[string]any) { m["iss"] = issuer.URL() }, key},
		{"wrong_audience", func(m map[string]any) { m["aud"] = peerAudience + "/v1/check" }, key},
		{"multiple_audiences", func(m map[string]any) { m["aud"] = []string{peerAudience, "other"} }, key},
		{"wrong_account", func(m map[string]any) { m["email"] = "other@production-example.iam.gserviceaccount.com" }, key},
		{"unverified_account", func(m map[string]any) { m["email_verified"] = false }, key},
		{"valid", nil, key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := map[string]any{"iss": oidc.GoogleIssuer, "sub": "123", "aud": peerAudience,
				"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "email": peerEmail, "email_verified": true}
			if tc.change != nil {
				tc.change(claims)
			}
			w := requestCheck(t, h, f.prove(t, remoteTarget), "Bearer "+issuer.Mint(t, tc.key, claims))
			if tc.name == "valid" {
				assertIdentity(t, w, "cipher-actor:production")
			} else {
				assertRefusal(t, w, 401, "remote_caller_refused")
			}
		})
	}
	if f.lookups.Load() != 1 {
		t.Fatalf("Cipher lookups = %d, want one for the valid Google token", f.lookups.Load())
	}
}

func TestRemoteIssuerOutageIsUnavailable(t *testing.T) {
	for _, endpoint := range []string{"discovery", "keys"} {
		t.Run(endpoint, func(t *testing.T) {
			f := newCheckFixture(t)
			s := f.service(t, []string{remoteOrigin})
			s.remote = fixtureRemote([]string{remoteOrigin})
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "test-google-key")
			h := s.handler(true)
			now := time.Now()
			claims := map[string]any{"iss": oidc.GoogleIssuer, "sub": "123", "aud": peerAudience,
				"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "email": peerEmail, "email_verified": true}
			if endpoint == "discovery" {
				claims["iss"] = issuer.URL()
				issuer.FailDiscovery(http.StatusServiceUnavailable)
				s.remote.verify = oidc.NewLazyVerifier(issuer.URL(), peerAudience).VerifyGoogleIdentity
			} else {
				issuer.FailKeys(http.StatusServiceUnavailable)
				s.remote.verify = oidc.NewWithKeys(oidc.GoogleIssuer, peerAudience, oidc.NewKeysAt(issuer.URL()+"/keys")).VerifyGoogleIdentity
			}
			in := f.prove(t, remoteTarget)
			assertRefusal(t, requestCheck(t, h, in, "Bearer "+issuer.Mint(t, key, claims)), 503, "verification_unavailable")
			if endpoint == "discovery" && issuer.DiscoveryRequests() == 0 || endpoint == "keys" && issuer.JWKSFetches() == 0 {
				t.Fatalf("verifier did not reach the failing %s endpoint", endpoint)
			}
			assertRefusal(t, requestCheck(t, h, in, "Bearer "+actorToken), 401, "remote_caller_refused")
			if f.lookups.Load() != 0 {
				t.Fatal("a request without a verified Google token reached Cipher")
			}
		})
	}
}
