// Package jws verifies the cryptographic fields shared by Cipher's internal proofs.
// Callers keep their own claim checks, key binding and replay stores.
package jws

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"github.com/go-jose/go-jose/v4"
)

// Verify checks one compact ES256 signature, the protected typ, an embedded public P-256
// key and a nonempty string jti. It returns the embedded key after verifying the signature.
// Claims must point to a fresh claim struct, and jti must point to that struct's string jti
// field. One encoding/json decode fills both, preserving case-insensitive and last-member
// matching. Errors never include input, key or payload bytes.
//
// Verify does not normalize compact: each caller applies its own reader's whitespace grammar
// first. The readers of a session proof and of a request object strip every space
// (StripSpaces), and the token endpoint's reread of a DPoP proof trims only the ends.
// It checks no audience, time, identity, enrollment or replay policy.
func Verify(compact, typ string, claims any, jti *string) (*jose.JSONWebKey, error) {
	signed, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return nil, errors.New("not a single compact ES256 JWS")
	}
	header := signed.Signatures[0].Protected
	if got, _ := header.ExtraHeaders[jose.HeaderType].(string); got != typ {
		return nil, errors.New("protected typ does not match")
	}
	key := header.JSONWebKey
	if key == nil {
		return nil, errors.New("no embedded public key")
	}
	pub, ok := key.Key.(*ecdsa.PublicKey)
	if !ok || pub.Curve.Params().Name != "P-256" {
		return nil, errors.New("key is not public EC P-256")
	}
	payload, err := signed.Verify(pub)
	if err != nil {
		return nil, errors.New("signature does not verify")
	}
	*jti = ""
	if err := json.Unmarshal(payload, claims); err != nil || *jti == "" {
		return nil, errors.New("claims need a nonempty string jti")
	}
	return key, nil
}

// StripSpaces removes every unicode.IsSpace rune from raw, for a reader whose grammar takes such a
// rune anywhere in a compact JWS. The original token remains the caller's stored or
// content-addressed text. An input without spaces is not copied.
func StripSpaces(raw string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, raw)
}
