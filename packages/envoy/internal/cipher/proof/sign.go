package proof

import (
	"crypto/ecdsa"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/sessionproof"
)

// The four functions below are sessionproof's under the names that the broker's own code and tests
// call. A client calls sessionproof, so that it does not link the Verifier.

func NewKey() (*ecdsa.PrivateKey, error) { return sessionproof.NewKey() }

func Thumbprint(pub *ecdsa.PublicKey) (string, error) { return sessionproof.Thumbprint(pub) }

func Sign(key *ecdsa.PrivateKey, enrollmentID, method, url string, now time.Time) (string, error) {
	return sessionproof.Sign(key, enrollmentID, method, url, now)
}

func SignLauncher(key *ecdsa.PrivateKey, launcherID, method, url string, now time.Time) (string, error) {
	return sessionproof.SignLauncher(key, launcherID, method, url, now)
}
