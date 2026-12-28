package ciphertest

import (
	"crypto/ecdsa"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// AuthorizationDetail is the detail a test fills in a request it signs with SignRequest.
type AuthorizationDetail = record.AuthorizationDetail

const KindLauncherCredential = record.KindLauncherCredential

// Limit is the address limit a test sets in a verifier's options (ciphertoken.Options.AddressLimit).
type Limit = ratelimit.Limit

func NewKey() (*ecdsa.PrivateKey, error) { return proof.NewKey() }

func Thumbprint(pub *ecdsa.PublicKey) (string, error) { return proof.Thumbprint(pub) }

func SignRequest(key *ecdsa.PrivateKey, audience string, details []AuthorizationDetail, reason, loginHint string, lifetimeSeconds *int, now time.Time) (string, error) {
	return record.Sign(key, audience, details, reason, loginHint, lifetimeSeconds, now)
}

func SignProof(key *ecdsa.PrivateKey, enrollmentID, method, url string, now time.Time) (string, error) {
	return proof.Sign(key, enrollmentID, method, url, now)
}

func SignLauncherProof(key *ecdsa.PrivateKey, launcherID, method, url string, now time.Time) (string, error) {
	return proof.SignLauncher(key, launcherID, method, url, now)
}

func SignDPoP(key *ecdsa.PrivateKey, htm, htu, nonce, ath string) (string, error) {
	return dpopproof.Sign(key, htm, htu, nonce, ath)
}
