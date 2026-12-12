package jws_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// The seven TestAJSONSerialized<Site>IsRefused tests in their owning packages are the reader
// inventory. This matrix exercises shared refusals through both complete proof profiles, and
// through the refusal-only login-hint pre-read, which uses the compact parse alone: it reads no
// hint for a row the parse refuses, and reads the hint for the two rows whose signature alone
// is wrong.
func TestEachSharedRefusalRefusesBothProfiles(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	const audience = "https://secrets.test"
	const target = audience + "/v1/requests"
	const proofTyp = "agent-secrets-proof+jwt"
	now := time.Now()
	perCall, err := proof.Sign(key, "enr-1", "POST", target, now)
	if err != nil {
		t.Fatal(err)
	}
	request, err := record.Sign(key, audience, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "EXAMPLE_TOKEN", Actions: []string{"inject"}},
	}, "read the example secret", "", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []struct {
		name, typ, compact, other string
		invalid                   error
		verify                    func(string) error
	}{
		{"session proof", proofTyp, perCall, request, proof.ErrInvalid, func(text string) error {
			// No representation shares a replay store with another representation.
			v := &proof.Verifier{
				Skew: time.Minute,
				Lookup: func(context.Context, string) (proof.Enrollment, bool, error) {
					return proof.Enrollment{Thumbprint: thumbprint}, true, nil
				},
				Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil },
			}
			_, err := v.Verify(context.Background(), text, "POST", target, now)
			return err
		}},
		{"request object", record.RequestTyp, request, perCall, record.ErrRequestInvalid, func(text string) error {
			_, err := record.VerifyRequestObject(text, audience, time.Minute, now)
			return err
		}},
	} {
		t.Run(profile.name, func(t *testing.T) {
			if err := profile.verify(profile.compact); err != nil {
				t.Fatalf("valid profile control: %v", err)
			}
			if err := profile.verify(profile.other); !errors.Is(err, profile.invalid) {
				t.Fatalf("cross-profile proof = %v, want the profile's invalid-proof error", err)
			}
			parsed, err := jose.ParseSignedCompact(profile.compact, []jose.SignatureAlgorithm{jose.ES256})
			if err != nil {
				t.Fatal(err)
			}
			payload := parsed.UnsafePayloadWithoutVerification()
			keyMaterial := base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32)))
			for name, text := range jwstest.Refusals(t, key, profile.typ, payload) {
				t.Run(name, func(t *testing.T) {
					err := profile.verify(text)
					if !errors.Is(err, profile.invalid) || errors.Is(err, record.ErrAudienceMismatch) {
						t.Fatalf("shared refusal = %v, want invalid proof and not an audience mismatch", err)
					}
					for _, secret := range append(strings.Split(text, "."), string(payload), keyMaterial) {
						if len(secret) >= 16 && strings.Contains(err.Error(), secret) {
							t.Fatal("proof refusal quoted token, key or payload bytes")
						}
					}
				})
			}
			for name, members := range map[string]string{
				"uppercase jti":      `,"JTI":"case-insensitive-id"}`,
				"last duplicate jti": `,"jti":"last-id"}`,
			} {
				t.Run(name, func(t *testing.T) {
					claims := append(append([]byte(nil), payload[:len(payload)-1]...), members...)
					if err := profile.verify(jwstest.Sign(t, key, profile.typ, claims)); err != nil {
						t.Fatalf("case-insensitive last-member control: %v", err)
					}
				})
			}
		})
	}
	t.Run("login-hint pre-read", func(t *testing.T) {
		checkTheLoginHintPreReadSkipsOnlyTheSignature(t, key, audience, perCall, now)
	})
	t.Run("full verification is the parse and then the signature", checkFullVerificationIsTheParseAndThenTheSignature)
	t.Run("shared crypto leaves profile and replay policy to callers", checkSharedCryptographyLeavesAudienceTimeAndReplayToCallers)
}

// signatureRows are the rows of jwstest.Refusals that differ from a valid proof in its
// signature alone: the compact parse takes them, and full verification refuses them.
var signatureRows = map[string]bool{"bad signature": true, "different public JWK": true}

// checkTheLoginHintPreReadSkipsOnlyTheSignature runs record.ClaimedLoginHint, the third reader,
// through the shared table: no hint for each row the compact parse refuses, and the hint for each
// row of signatureRows, since the pre-read verifies no signature and authenticates nobody.
func checkTheLoginHintPreReadSkipsOnlyTheSignature(t *testing.T, key *ecdsa.PrivateKey, audience, perCall string, now time.Time) {
	const hint = "ada@example.com"
	compact, err := record.Sign(key, audience, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "devbox.example"},
	}, "log in the example machine", hint, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := record.ClaimedLoginHint(compact); got != hint {
		t.Fatalf("valid control's login hint = %q, want %q", got, hint)
	}
	if got := record.ClaimedLoginHint(perCall); got != "" {
		t.Fatalf("cross-profile proof's login hint = %q, want none", got)
	}
	parsed, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	payload := parsed.UnsafePayloadWithoutVerification()
	for name, text := range jwstest.Refusals(t, key, record.RequestTyp, payload) {
		t.Run(name, func(t *testing.T) {
			want := ""
			if signatureRows[name] {
				want = hint
			}
			if got := record.ClaimedLoginHint(text); got != want {
				t.Fatalf("login-hint pre-read = %q, want %q", got, want)
			}
		})
	}
	for name, members := range map[string]string{
		"uppercase jti":      `,"JTI":"case-insensitive-id"}`,
		"last duplicate jti": `,"jti":"last-id"}`,
	} {
		t.Run(name, func(t *testing.T) {
			claims := append(append([]byte(nil), payload[:len(payload)-1]...), members...)
			if got := record.ClaimedLoginHint(jwstest.Sign(t, key, record.RequestTyp, claims)); got != hint {
				t.Fatalf("case-insensitive last-member control's login hint = %q, want %q", got, hint)
			}
		})
	}
}

// checkFullVerificationIsTheParseAndThenTheSignature runs every shared refusal through jws.Parse
// and jws.Verify. Verify refuses each row the parse refuses with the parse's own error, and the
// rows of signatureRows pass the parse, with their claims decoded, and fail Verify on the
// signature.
func checkFullVerificationIsTheParseAndThenTheSignature(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const typ = "agent-secrets-proof+jwt"
	payload := []byte(`{"jti":"synthetic-id"}`)
	type claims struct {
		JTI string `json:"jti"`
	}
	rows := jwstest.Refusals(t, key, typ, payload)
	rows["valid control"] = jwstest.Sign(t, key, typ, payload)
	for name, text := range rows {
		t.Run(name, func(t *testing.T) {
			var read, verified claims
			parseErr := jws.Parse(text, typ, &read, &read.JTI)
			got, verifyErr := jws.Verify(text, typ, &verified, &verified.JTI)
			switch {
			case name == "valid control":
				if parseErr != nil || verifyErr != nil || got == nil || read.JTI != "synthetic-id" || verified.JTI != "synthetic-id" {
					t.Fatalf("valid control: parse %v, verify %v", parseErr, verifyErr)
				}
			case signatureRows[name]:
				if parseErr != nil || read.JTI != "synthetic-id" {
					t.Fatalf("parse of a proof whose signature alone is wrong = %v, jti %q; want it read", parseErr, read.JTI)
				}
				if verifyErr == nil || verifyErr.Error() != "signature does not verify" {
					t.Fatalf("full verification of a proof whose signature alone is wrong = %v, want the signature refused", verifyErr)
				}
			case parseErr == nil || verifyErr == nil || parseErr.Error() != verifyErr.Error():
				t.Fatalf("parse refused %v and full verification %v, want the parse's refusal from both", parseErr, verifyErr)
			}
		})
	}
}

func checkSharedCryptographyLeavesAudienceTimeAndReplayToCallers(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"agent-secrets-proof+jwt", record.RequestTyp, "dpop+jwt"} {
		t.Run(typ, func(t *testing.T) {
			for _, payload := range []string{
				`{"jti":"same-id"}`,
				`{"jti":"same-id","aud":"another-audience","iat":1,"exp":2}`,
				`{"jti":"first-id","JTI":"same-id"}`,
			} {
				compact := jwstest.Sign(t, key, typ, []byte(payload))
				// Verifying the same signed object twice must not spend its jti.
				for range 2 {
					var c struct {
						JTI string `json:"jti"`
					}
					got, err := jws.Verify(compact, typ, &c, &c.JTI)
					if err != nil || c.JTI != "same-id" || got == nil {
						t.Fatalf("shared crypto added profile or replay policy: jti %q, error %v", c.JTI, err)
					}
				}
			}
		})
	}
}
