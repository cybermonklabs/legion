package cipherclient

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
)

func TestAJSONSerializedIDTokenIsRefused(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey := func(curve elliptic.Curve) *ecdsa.PrivateKey {
		t.Helper()
		key, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	p256, p384, p521 := ecKey(elliptic.P256()), ecKey(elliptic.P384()), ecKey(elliptic.P521())
	for _, row := range []struct {
		algorithm jose.SignatureAlgorithm
		key       crypto.Signer
	}{
		{jose.RS256, rsaKey}, {jose.RS384, rsaKey}, {jose.RS512, rsaKey},
		{jose.ES256, p256}, {jose.ES384, p384}, {jose.ES512, p521},
		{jose.PS256, rsaKey}, {jose.PS384, rsaKey}, {jose.PS512, rsaKey},
	} {
		t.Run(string(row.algorithm), func(t *testing.T) {
			// A synthetic issuer fixture uses a fresh asymmetric key. No embedded key or
			// internal proof claims belong to this unverified label reader.
			signer, err := jose.NewSigner(jose.SigningKey{Algorithm: row.algorithm, Key: row.key}, (&jose.SignerOptions{}).WithType("JWT"))
			if err != nil {
				t.Fatal(err)
			}
			signed, err := signer.Sign([]byte(`{"email":"Ada@Example.com","aud":"another-client","exp":1,"email_verified":false}`))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := signed.Verify(row.key.Public()); err != nil {
				t.Fatalf("the fixture's real signature does not verify: %v", err)
			}
			compact, err := signed.CompactSerialize()
			if err != nil {
				t.Fatal(err)
			}
			for name, text := range jwstest.CompactControls(t, compact) {
				t.Run(name, func(t *testing.T) {
					if person, err := PersonOf(text); err != nil || person != "ada@example.com" {
						t.Fatalf("compact identity label = %q, %v; want ada@example.com", person, err)
					}
				})
			}
			for name, text := range jwstest.JSONSerializations(t, compact) {
				t.Run(name, func(t *testing.T) {
					if _, err := PersonOf(text); err == nil {
						t.Fatal("accepted a JSON-serialized ID token with the compact control's signed bytes")
					}
				})
			}
			t.Run("an unverified compact label", func(t *testing.T) {
				// PersonOf labels a local sign-in. The broker, not this client, verifies it.
				// Change a real signature and prove it no longer verifies before reading it.
				parts := strings.Split(compact, ".")
				signature, err := base64.RawURLEncoding.DecodeString(parts[2])
				if err != nil {
					t.Fatal(err)
				}
				signature[0] ^= 0x80
				parts[2] = base64.RawURLEncoding.EncodeToString(signature)
				unverified := strings.Join(parts, ".")
				parsed, err := jose.ParseSignedCompact(unverified, []jose.SignatureAlgorithm{row.algorithm})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := parsed.Verify(row.key.Public()); err == nil {
					t.Fatal("the changed signature still verifies")
				}
				if person, err := PersonOf(unverified); err != nil || person != "ada@example.com" {
					t.Fatalf("unverified compact identity label = %q, %v; want ada@example.com", person, err)
				}
			})
		})
	}
}
