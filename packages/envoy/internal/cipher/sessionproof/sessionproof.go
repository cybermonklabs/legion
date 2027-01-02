// Package sessionproof makes and signs the proof that a client sends the broker with each call: that
// it holds the key of its enrolled session, or of its launcher credential. Package proof is the
// broker's half, which checks one. A client links this package alone.
package sessionproof

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
)

const Type = "agent-secrets-proof+jwt"

// Claims is a session proof's payload: exactly one of EnrollmentID or LauncherID identifies who
// is proving they hold the signing key — an enrolled session (eid) or a key-bound launcher
// credential authenticating itself directly (lid, machine logins).
type Claims struct {
	JTI          string `json:"jti"`
	IssuedAt     int64  `json:"iat"`
	Method       string `json:"htm"`
	URL          string `json:"htu"`
	EnrollmentID string `json:"eid,omitempty"`
	LauncherID   string `json:"lid,omitempty"`
}

func NewKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

func Thumbprint(pub *ecdsa.PublicKey) (string, error) {
	return ThumbprintOf(jose.JSONWebKey{Key: pub})
}

func ThumbprintOf(jwk jose.JSONWebKey) (string, error) {
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

func sign(key *ecdsa.PrivateKey, method, url string, now time.Time, c Claims) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, &jose.SignerOptions{
		EmbedJWK:     true,
		ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: Type},
	})
	if err != nil {
		return "", err
	}
	c.JTI = uuid.NewString()
	c.IssuedAt = now.Unix()
	c.Method = method
	c.URL = url
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return sig.CompactSerialize()
}

func Sign(key *ecdsa.PrivateKey, enrollmentID, method, url string, now time.Time) (string, error) {
	return sign(key, method, url, now, Claims{EnrollmentID: enrollmentID})
}

func SignLauncher(key *ecdsa.PrivateKey, launcherID, method, url string, now time.Time) (string, error) {
	return sign(key, method, url, now, Claims{LauncherID: launcherID})
}
