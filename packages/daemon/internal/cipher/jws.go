package cipher

import (
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
)

const (
	requestTyp = "agent-secrets-request+jwt"
	proofTyp   = "agent-secrets-proof+jwt"

	requestLifetimeSeconds = 600
)

type authorizationDetail struct {
	Type       string `json:"type"`
	Identifier string `json:"identifier"`
	Service    string `json:"service,omitempty"`
}

type requestClaims struct {
	Issuer               string                `json:"iss"`
	Audience             string                `json:"aud"`
	JTI                  string                `json:"jti"`
	IssuedAt             int64                 `json:"iat"`
	Expires              int64                 `json:"exp"`
	AuthorizationDetails []authorizationDetail `json:"authorization_details"`
	Reason               string                `json:"reason,omitempty"`
}

type proofClaims struct {
	JTI        string `json:"jti"`
	IssuedAt   int64  `json:"iat"`
	Method     string `json:"htm"`
	URL        string `json:"htu"`
	LauncherID string `json:"lid"`
}

// PublicKeyThumbprint gives the unpadded base64url RFC 7638 digest of the public key.
func PublicKeyThumbprint(pub *ecdsa.PublicKey) (string, error) {
	jwk := jose.JSONWebKey{Key: pub}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

func signRequestObject(key *ecdsa.PrivateKey, audience, host string, now time.Time) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: requestTyp},
	})
	if err != nil {
		return "", err
	}
	iss, err := PublicKeyThumbprint(&key.PublicKey)
	if err != nil {
		return "", err
	}
	iat := now.Unix()
	payload, err := json.Marshal(requestClaims{
		Issuer:   iss,
		Audience: audience,
		JTI:      uuid.NewString(),
		IssuedAt: iat,
		Expires:  iat + requestLifetimeSeconds,
		AuthorizationDetails: []authorizationDetail{
			{Type: "launcher_credential", Identifier: host, Service: launcherService},
		},
	})
	if err != nil {
		return "", err
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return sig.CompactSerialize()
}

func signLauncherProof(key *ecdsa.PrivateKey, lid, method, url string, now time.Time) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: proofTyp},
	})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(proofClaims{
		JTI:        uuid.NewString(),
		IssuedAt:   now.Unix(),
		Method:     method,
		URL:        url,
		LauncherID: lid,
	})
	if err != nil {
		return "", err
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return sig.CompactSerialize()
}
