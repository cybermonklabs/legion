package ciphertoken

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc9449"
	"authelia.com/provider/oauth2/token/jose"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

const (
	ConnectionProofMethod = oauthwire.ConnectionProofMethod
	ConnectionProofTarget = oauthwire.ConnectionProofTarget
)

type ProofClaimError struct {
	Claim string
}

func (e *ProofClaimError) Error() string { return ErrProofInvalid.Error() + ": " + e.Claim }

func (e *ProofClaimError) Unwrap() error { return ErrProofInvalid }

func VerifyConnectionProof(proof, token, nonce, boundThumbprint string, now time.Time) error {
	parsed, err := rfc9449.ParseProof(proof, proofAlgorithms)
	if err != nil {
		return &ProofClaimError{Claim: parseRefusalClaim(proof, err)}
	}
	sum := sha256.Sum256([]byte(token))
	switch {
	case parsed.Method != ConnectionProofMethod:
		return &ProofClaimError{Claim: "htm"}
	case parsed.URL != ConnectionProofTarget:
		return &ProofClaimError{Claim: "htu"}
	case parsed.IssuedAt.After(now.Add(ProofClockSkew)) || now.After(parsed.IssuedAt.Add(ProofLifespan+ProofClockSkew)):
		return &ProofClaimError{Claim: "iat"}
	case parsed.AccessTokenHash == "" ||
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(parsed.AccessTokenHash)) != 1:
		return &ProofClaimError{Claim: "ath"}
	case nonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(parsed.Nonce)) != 1:
		return &ProofClaimError{Claim: "nonce"}
	case boundThumbprint == "" || parsed.Thumbprint != boundThumbprint:
		return ErrKeyMismatch
	}
	return nil
}

var quotedClaim = regexp.MustCompile(`'([a-z]+)'`)

func parseRefusalClaim(proof string, err error) string {
	if header, _, found := strings.Cut(proof, "."); found {
		var fields struct {
			Alg string `json:"alg"`
			Typ string `json:"typ"`
		}
		if raw, decodeErr := base64.RawURLEncoding.DecodeString(header); decodeErr == nil && json.Unmarshal(raw, &fields) == nil {
			if !slices.Contains(proofAlgorithms, jose.SignatureAlgorithm(fields.Alg)) {
				return "alg"
			}
			if fields.Typ != "dpop+jwt" {
				return "typ"
			}
		}
	}
	hint := oauth2.ErrorToRFC6749Error(err).HintField
	if match := quotedClaim.FindStringSubmatch(hint); match != nil {
		return match[1]
	}
	if strings.Contains(hint, "signature") {
		return "signature"
	}
	return "jws"
}
