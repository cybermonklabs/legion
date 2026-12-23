package machine

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestAJSONSerializedEmbeddedJWKIsRefused(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	want, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	compact, err := record.Sign(key, testAudience, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "devbox.example"},
	}, "log in the example machine", "ada@example.com", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	// ApplyDecision reaches this reader only after the stored request verifies. Prove that
	// prerequisite without opening a database, rather than accepting a malformed fixture.
	if _, err := record.VerifyStoredRequestObject(compact, testAudience, "", time.Minute, now); err != nil {
		t.Fatalf("stored compact request: %v", err)
	}
	for name, text := range jwstest.CompactControls(t, compact) {
		t.Run(name, func(t *testing.T) {
			raw, err := embeddedJWK(text)
			if err != nil {
				t.Fatalf("compact stored key: %v", err)
			}
			var jwk jose.JSONWebKey
			if err := json.Unmarshal(raw, &jwk); err != nil {
				t.Fatal(err)
			}
			pub, ok := jwk.Key.(*ecdsa.PublicKey)
			if !ok {
				t.Fatalf("stored key = %T, want the signer's public key", jwk.Key)
			}
			got, err := proof.Thumbprint(pub)
			if err != nil || got != want {
				t.Fatalf("stored key thumbprint = %q, %v; want %q", got, err, want)
			}
		})
	}
	for name, text := range jwstest.JSONSerializations(t, compact) {
		t.Run(name, func(t *testing.T) {
			if _, err := embeddedJWK(text); err == nil {
				t.Fatal("accepted a JSON-serialized stored key with the compact control's signed bytes")
			}
		})
	}
	// The shared table's "bad signature" row: the stored-key reread verifies the signature in
	// full, so an object whose header, key and claims are as signed is still refused.
	t.Run("bad signature", func(t *testing.T) {
		if raw, err := embeddedJWK(jwstest.BadSignature(t, compact)); !errors.Is(err, record.ErrRequestInvalid) || raw != nil {
			t.Fatalf("stored key of a request whose signature does not verify = %s, %v; want record.ErrRequestInvalid", raw, err)
		}
	})
}
