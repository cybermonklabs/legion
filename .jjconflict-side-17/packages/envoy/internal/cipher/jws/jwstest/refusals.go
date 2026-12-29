package jwstest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"testing"

	"github.com/go-jose/go-jose/v4"
)

// Sign signs raw claims with the public embedded key and protected typ of an internal proof.
// These are synthetic, own-signer fixtures, not captures from an identity provider.
func Sign(t testing.TB, key *ecdsa.PrivateKey, typ string, payload []byte) string {
	t.Helper()
	return signHeader(t, key, map[string]any{
		"alg": "ES256", "typ": typ, "jwk": jose.JSONWebKey{Key: &key.PublicKey},
	}, payload)
}

// Refusals changes one shared cryptographic condition of a valid proof at a time.
// Callers supply their own typ and valid profile claims, and exercise their real reader.
func Refusals(t testing.TB, key *ecdsa.PrivateKey, typ string, payload []byte) map[string]string {
	t.Helper()
	header := map[string]any{"alg": "ES256", "typ": typ, "jwk": jose.JSONWebKey{Key: &key.PublicKey}}
	compact := signHeader(t, key, header, payload)
	parts := compactParts(t, compact)
	rows := JSONSerializations(t, compact)
	rows["malformed compact"] = parts[0] + ".not-base64%." + parts[2]
	rows["too few segments"] = parts[0] + "." + parts[1]
	rows["too many segments"] = compact + ".extra"
	rows["general JSON with two signatures"] = marshal(t, map[string]any{
		"payload": parts[1],
		"signatures": []map[string]string{
			{"protected": parts[0], "signature": parts[2]},
			{"protected": parts[0], "signature": parts[2]},
		},
	})
	changeHeader := func(name, field string, value any) {
		h := maps.Clone(header)
		if value == nil {
			delete(h, field)
		} else {
			h[field] = value
		}
		rows[name] = signHeader(t, key, h, payload)
	}
	changeHeader("wrong algorithm", "alg", "ES384")
	changeHeader("wrong typ", "typ", "JWT")
	changeHeader("missing typ", "typ", nil)
	changeHeader("nonstring typ", "typ", 17)
	untyped := compactParts(t, rows["missing typ"])
	rows["flattened JSON with an unprotected typ"] = marshal(t, map[string]any{
		"protected": untyped[0], "payload": untyped[1], "signature": untyped[2],
		"header": map[string]string{"typ": typ},
	})
	changeHeader("missing JWK", "jwk", nil)
	changeHeader("malformed JWK", "jwk", "not-a-key")
	changeHeader("wrong key type", "jwk", jose.JSONWebKey{Key: []byte("synthetic-shared-key")})
	changeHeader("private JWK", "jwk", jose.JSONWebKey{Key: key})
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	changeHeader("different public JWK", "jwk", jose.JSONWebKey{Key: &other.PublicKey})
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	changeHeader("non-P256 JWK", "jwk", jose.JSONWebKey{Key: &p384.PublicKey})
	rows["bad signature"] = BadSignature(t, compact)
	for name, claims := range map[string]string{
		"malformed claims": `{"jti":`,
		"array claims":     `[{"jti":"synthetic-id"}]`,
		"string claims":    `"synthetic-payload"`,
		"null claims":      `null`,
	} {
		rows[name] = signHeader(t, key, header, []byte(claims))
	}
	for name, value := range map[string]json.RawMessage{
		"missing jti": nil,
		"empty jti":   json.RawMessage(`""`),
		"number jti":  json.RawMessage(`17`),
		"boolean jti": json.RawMessage(`true`),
		"object jti":  json.RawMessage(`{}`),
		"array jti":   json.RawMessage(`[]`),
		"null jti":    json.RawMessage(`null`),
	} {
		var claims map[string]json.RawMessage
		if err := json.Unmarshal(payload, &claims); err != nil {
			t.Fatal(err)
		}
		if value == nil {
			delete(claims, "jti")
		} else {
			claims["jti"] = value
		}
		rows[name] = signHeader(t, key, header, []byte(marshal(t, claims)))
	}
	return rows
}

// BadSignature is compact with the first bit of its signature flipped: the header and payload
// are as signed, and the signature no longer verifies under any key. It is the "bad signature"
// row of Refusals, for a reader that takes a whole signed object of its own.
func BadSignature(t testing.TB, compact string) string {
	t.Helper()
	parts := compactParts(t, compact)
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	signature[0] ^= 0x80
	return parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// signHeader builds even headers the normal JOSE signer refuses, such as a private embedded
// JWK. Signing those exact bytes keeps each refusal independent of an invalid signature.
func signHeader(t testing.TB, key *ecdsa.PrivateKey, header map[string]any, payload []byte) string {
	t.Helper()
	input := base64.RawURLEncoding.EncodeToString([]byte(marshal(t, header))) + "." + base64.RawURLEncoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	var signature [64]byte
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(signature[:])
}

func marshal(t testing.TB, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
