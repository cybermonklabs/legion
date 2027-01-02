package cipherclient

import (
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dpopproof"
)

// NewTokenFilesSnapshotTransport loads one token and key pair for an invocation. Each exchange
// signs a new proof with that pair, even if another process replaces the files between exchanges.
func NewTokenFilesSnapshotTransport(files TokenFiles, base http.RoundTripper, now func() time.Time) (http.RoundTripper, error) {
	origin, err := files.check()
	if err != nil {
		return nil, err
	}
	token, err := dispatchFileToken(files.TokenFile)
	if err != nil {
		return nil, err
	}
	key, err := dispatchFileKey(files.KeyFile)
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = http.DefaultTransport
	}
	proofOrigin := files.ProofOrigin
	if proofOrigin == "" {
		proofOrigin = origin
	}
	return &fileCredentialSnapshot{origin: origin, proofOrigin: proofOrigin, token: token, key: key, base: base, now: now}, nil
}

type fileCredentialSnapshot struct {
	origin      string
	proofOrigin string
	token       string
	key         *ecdsa.PrivateKey
	base        http.RoundTripper
	now         func() time.Time
}

func (t *fileCredentialSnapshot) RoundTrip(r *http.Request) (*http.Response, error) {
	if target := credentialRequestOrigin(r); target != t.origin {
		closeCredentialRequest(r)
		return nil, fmt.Errorf("the token %s names is for the configured Dispatch origin %s only", dispatchTokenFileVar, t.origin)
	}
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	proof, err := dpopproof.SignAt(t.key, strings.ToUpper(r.Method), t.proofOrigin+path, "", dpopproof.TokenHash(t.token), t.now())
	if err != nil {
		closeCredentialRequest(r)
		return nil, err
	}
	signed := authorizedCredentialRequest(r, t.token)
	signed.Header.Set("DPoP", proof)
	if signed.Header.Get("Idempotency-Key") != "" || signed.Header.Get("X-Idempotency-Key") != "" {
		signed.GetBody = nil
	}
	resp, err := t.base.RoundTrip(signed)
	return resp, brokerIOError(err)
}
