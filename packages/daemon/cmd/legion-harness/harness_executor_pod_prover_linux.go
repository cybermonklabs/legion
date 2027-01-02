package main

import (
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
)

// enrolmentSigner is the broker client's harness enrolment signer. The executor signs a challenge
// only through it: it refuses any URL but <broker>/v1/harness-enrollments/<claim>/<the nonce of
// the exporter it is given>, so the harness cannot use the executor's key to sign a proof for any
// other broker route.
type enrolmentSigner interface {
	HarnessEnrollmentExporter(state tls.ConnectionState, claim string) ([]byte, error)
	HarnessEnrollmentNonce(exporter []byte) string
	SignHarnessEnrollmentProof(key *ecdsa.PrivateKey, enrollmentID, broker, claim, target string, exporter []byte, now time.Time) (string, error)
}

// errNoSigner is every answer of a build whose broker client has no harness enrolment signer.
var errNoSigner = errors.New("this build's broker client has no harness enrolment signer, so the executor signs no enrolment proof")

// noSigner signs nothing. It stands in until the broker client's signer is linked, so that a pod
// started on such a build fails at its first challenge and says why, instead of signing through
// code that does not check the URL.
type noSigner struct{}

func (noSigner) HarnessEnrollmentExporter(tls.ConnectionState, string) ([]byte, error) {
	return nil, errNoSigner
}

func (noSigner) HarnessEnrollmentNonce([]byte) string { return "" }

func (noSigner) SignHarnessEnrollmentProof(*ecdsa.PrivateKey, string, string, string, string, []byte, time.Time) (string, error) {
	return "", errNoSigner
}

// podSigner is the signer a pod executor signs with.
var podSigner enrolmentSigner = noSigner{}

// keyProver signs each link's challenge with the pod's enrolled key.
type keyProver struct {
	signer    enrolmentSigner
	broker    string
	key       *ecdsa.PrivateKey
	enrolment *keyEnrolment
	now       func() time.Time
}

var _ tunnel.Prover = (*keyProver)(nil)

// loadEnrolmentKey reads key.pem from dir as the broker client reads a pod's key. Any other answer
// to MachineKey's questions makes it generate a random key instead, which would sign proofs the
// broker cannot match to the enrolment.
func loadEnrolmentKey(dir string) (*ecdsa.PrivateKey, error) {
	key, err := cipherclient.MachineKey(func(name string) string {
		switch name {
		case cipherclient.IdentityVar:
			return cipherclient.IdentityKubernetes
		case cipherclient.KeyDirVar:
			return dir
		}
		return ""
	})
	if err != nil {
		return nil, fmt.Errorf("load the enrolment key: %w", err)
	}
	return key, nil
}

// Prove signs proofURL for this connection. The tunnel has already checked the URL against its own
// nonce; the signer checks it again against its own exporter. The two derivations must agree, or
// the broker would verify a nonce the harness did not derive.
func (p *keyProver) Prove(state tls.ConnectionState, claim, proofURL string) (string, error) {
	id, ok := p.enrolment.ID()
	if !ok {
		return "", errors.New("the pod's key has no enrolment to prove")
	}
	exporter, err := p.signer.HarnessEnrollmentExporter(state, claim)
	if err != nil {
		return "", err
	}
	nonce, err := tunnel.Nonce(state, claim)
	if err != nil {
		return "", err
	}
	if signed := p.signer.HarnessEnrollmentNonce(exporter); signed != nonce {
		return "", fmt.Errorf("the signer's nonce %q is not the link's %q for the same connection", signed, nonce)
	}
	return p.signer.SignHarnessEnrollmentProof(p.key, id, p.broker, claim, proofURL, exporter, p.now())
}
