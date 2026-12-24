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
	Type       string   `json:"type"`
	Identifier string   `json:"identifier"`
	Actions    []string `json:"actions,omitempty"`
	Service    string   `json:"service,omitempty"`
}

type requestClaims struct {
	Issuer               string                `json:"iss"`
	Audience             string                `json:"aud"`
	JTI                  string                `json:"jti"`
	IssuedAt             int64                 `json:"iat"`
	Expires              int64                 `json:"exp"`
	AuthorizationDetails []authorizationDetail `json:"authorization_details"`
	Reason               string                `json:"reason,omitempty"`
	LifetimeSeconds      *int                  `json:"lifetime_seconds,omitempty"`
}

type proofClaims struct {
	JTI          string `json:"jti"`
	IssuedAt     int64  `json:"iat"`
	Method       string `json:"htm"`
	URL          string `json:"htu"`
	EnrollmentID string `json:"eid,omitempty"`
	LauncherID   string `json:"lid,omitempty"`
}

func thumbprint(pub *ecdsa.PublicKey) (string, error) {
	jwk := jose.JSONWebKey{Key: pub}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

func signRequestObject(key *ecdsa.PrivateKey, audience, host string, now time.Time) (string, error) {
	return signRequest(key, requestClaims{
		Audience:             audience,
		AuthorizationDetails: []authorizationDetail{{Type: "launcher_credential", Identifier: host, Service: launcherService}},
	}, now)
}

func signSecretRequest(key *ecdsa.PrivateKey, audience string, names []string, reason string, lifetime int, now time.Time) (string, error) {
	details := make([]authorizationDetail, len(names))
	for i, name := range names {
		details[i] = authorizationDetail{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}}
	}
	return signRequest(key, requestClaims{Audience: audience, AuthorizationDetails: details, Reason: reason, LifetimeSeconds: &lifetime}, now)
}

func signRequest(key *ecdsa.PrivateKey, claims requestClaims, now time.Time) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: requestTyp},
	})
	if err != nil {
		return "", err
	}
	iss, err := thumbprint(&key.PublicKey)
	if err != nil {
		return "", err
	}
	iat := now.Unix()
	claims.Issuer, claims.JTI, claims.IssuedAt, claims.Expires = iss, uuid.NewString(), iat, iat+requestLifetimeSeconds
	payload, err := json.Marshal(claims)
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
	return signProof(key, proofClaims{LauncherID: lid}, method, url, now)
}

func signSessionProof(key *ecdsa.PrivateKey, eid, method, url string, now time.Time) (string, error) {
	return signProof(key, proofClaims{EnrollmentID: eid}, method, url, now)
}

func signProof(key *ecdsa.PrivateKey, claims proofClaims, method, url string, now time.Time) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: proofTyp},
	})
	if err != nil {
		return "", err
	}
	claims.JTI, claims.IssuedAt, claims.Method, claims.URL = uuid.NewString(), now.Unix(), method, url
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return sig.CompactSerialize()
}
