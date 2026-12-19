package brokercall

import (
	"context"
	"crypto/ecdsa"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// ProofSigner signs one broker call and returns the compact JWS for its Proof header: all a call
// that asks for no secret needs, such as agent-secrets's machine and grant commands' launcher
// signer.
type ProofSigner interface {
	Sign(method, url string) (string, error)
}

// Signer is a session's ProofSigner, which also builds and signs a credential-request object
// naming the secrets the session is asking for, the lifetime its grant lasts (lifetimeSeconds, or
// nil when it lasts until the session ends) and the target that narrows its one secret
// (locations, record.TargetLocations, nil for none). audience is the broker the object is for.
type Signer interface {
	ProofSigner
	SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetimeSeconds *int, locations []string) (string, error)
}

// Reenroller is a signer that can replace an enrollment the broker no longer holds: a person's
// sign-in on a box, and a machine that registered its own session there. Nothing else is one — a
// box or pod its launcher enrolled is the launcher's to enrol again, and a launcher proof names no
// enrollment at all.
type Reenroller interface {
	Reenroll(ctx context.Context) error
}

// KeySigner signs for the enrollment EnrollmentID with the session key Key that enrollment
// holds: an agent box's or a pod's own key, and a service's pod enrolled in its own process
// (CreatePodEnrollment). It never registers the session again. Each proof and request object is
// signed at the wall clock's now, the clock the broker checks its skew against.
type KeySigner struct {
	Key          *ecdsa.PrivateKey
	EnrollmentID string
}

// Sign is the Proof header of one call of the enrollment (proof.Sign).
func (s *KeySigner) Sign(method, url string) (string, error) {
	return proof.Sign(s.Key, s.EnrollmentID, method, url, time.Now())
}

// SignRequestObject is the signed credential-request object of a request for names, one detail of
// each to inject, the first carrying locations (record.SecretDetails).
func (s *KeySigner) SignRequestObject(audience cipheraddr.Address, names []string, reason string, lifetimeSeconds *int, locations []string) (string, error) {
	return record.Sign(s.Key, audience.Raw(), record.SecretDetails(names, locations), reason, "", lifetimeSeconds, time.Now())
}
