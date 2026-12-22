package oauth

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

func TestAJSONSerializedProofKeyIsRefused(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	want, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	const target = "https://secrets.test/v1/oauth/token"
	// SignAt is the real client signer. Its protected dpop+jwt, embedded P-256 key and
	// jti/htm/htu/iat are the same shape as oauth_test's dpopProofAt fixture producer.
	compact, err := dpopproof.SignAt(key, http.MethodPost, target, "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	read := func(text string) (json.RawMessage, error) {
		r := httptest.NewRequest(http.MethodPost, target, nil)
		r.Header.Set("DPoP", text)
		return proofKey(r, want)
	}
	parsed, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	controls := jwstest.CompactControls(t, compact)
	refusals := jwstest.Refusals(t, key, "dpop+jwt", parsed.UnsafePayloadWithoutVerification())
	for _, typ := range []string{"agent-secrets-proof+jwt", record.RequestTyp} {
		refusals["cross-profile "+typ] = jwstest.Sign(t, key, typ, parsed.UnsafePayloadWithoutVerification())
	}
	// proofKey trims only the ends, so an internal space or tab is refused.
	for _, name := range []string{"compact with payload space", "compact with signature tab"} {
		refusals[name] = controls[name]
		delete(controls, name)
	}
	for name, text := range controls {
		t.Run(name, func(t *testing.T) {
			raw, err := read(text)
			if err != nil {
				t.Fatalf("compact DPoP key: %v", err)
			}
			var jwk jose.JSONWebKey
			if err := json.Unmarshal(raw, &jwk); err != nil {
				t.Fatal(err)
			}
			pub, ok := jwk.Key.(*ecdsa.PublicKey)
			if !ok {
				t.Fatalf("DPoP key = %T, want the signer's public key", jwk.Key)
			}
			got, err := proof.Thumbprint(pub)
			if err != nil || got != want {
				t.Fatalf("DPoP key thumbprint = %q, %v; want %q", got, err, want)
			}
		})
	}
	for name, text := range refusals {
		t.Run(name, func(t *testing.T) {
			_, err := read(text)
			if err == nil {
				t.Fatal("accepted a refused DPoP serialization or cryptographic field")
			}
			for _, secret := range append(strings.Split(text, "."), string(parsed.UnsafePayloadWithoutVerification())) {
				if len(secret) >= 16 && strings.Contains(err.Error(), secret) {
					t.Fatal("DPoP refusal quoted token or payload bytes")
				}
			}
		})
	}
	t.Run("bound thumbprint still belongs to the caller", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, target, nil)
		r.Header.Set("DPoP", compact)
		if _, err := proofKey(r, "another-bound-key"); err == nil {
			t.Fatal("accepted a valid proof from a key other than the library-bound key")
		}
	})
}
