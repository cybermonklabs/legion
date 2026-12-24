package actor

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestPinnedActorClaims(t *testing.T) {
	const issuer = "https://issuer.example.test"
	const audience = "cipher-actor-bootstrap"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	set, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test-key", Algorithm: "ES256", Use: "sig"}}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(issuer, audience, set)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, name := range []string{"valid", "issuer", "audience", "worker", "wrong-signing-key", "absent-uid", "expired", "absent-expiry", "future-nbf", "absent-nbf"} {
		t.Run(name, func(t *testing.T) {
			claims := jwt.Claims{Issuer: issuer, Audience: jwt.Audience{audience}, Subject: "actor/space/name", NotBefore: jwt.NewNumericDate(now.Add(-time.Minute)), Expiry: jwt.NewNumericDate(now.Add(time.Minute))}
			uid, signingKey := "registered-uid", key
			switch name {
			case "issuer":
				claims.Issuer = "https://different.example.test"
			case "audience":
				claims.Audience = jwt.Audience{"another-route"}
			case "worker":
				claims.Subject = "worker-for-actor/space/name"
			case "wrong-signing-key":
				signingKey = other
			case "absent-uid":
				uid = ""
			case "expired":
				claims.Expiry = jwt.NewNumericDate(now.Add(-time.Second))
			case "absent-expiry":
				claims.Expiry = nil
			case "future-nbf":
				claims.NotBefore = jwt.NewNumericDate(now.Add(time.Second))
			case "absent-nbf":
				claims.NotBefore = nil
			}
			signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: signingKey, KeyID: "test-key"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{"actor.ate.dev": map[string]string{"actorUID": uid}}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			got, err := v.Verify(t.Context(), raw)
			if name == "valid" {
				if err != nil || got != "registered-uid" {
					t.Fatalf("UID = %q, error = %v", got, err)
				}
			} else if err == nil || got != "" {
				t.Fatalf("refused assertion returned UID = %q, error = %v", got, err)
			}
		})
	}
}
