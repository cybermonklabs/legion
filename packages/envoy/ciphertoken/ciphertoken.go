// Package ciphertoken publishes the verifier of the broker's access tokens. The facts that a token
// carries, such as its scopes and its CI run, are cipheroauth's.
package ciphertoken

import (
	"net/http"
	"time"

	internal "github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

type (
	Account           = internal.Account
	AccountToken      = internal.AccountToken
	AccountTokenError = internal.AccountTokenError
	Caller            = internal.Caller
	Introspection     = internal.Introspection
	Options           = internal.Options
	ProofClaimError   = internal.ProofClaimError
	RequestProof      = internal.RequestProof
	Verified          = internal.Verified
	Verifier          = internal.Verifier
	GoogleAccount     = internal.GoogleAccount
	WaitArm           = internal.WaitArm
)

var (
	ErrNotPresented      = internal.ErrNotPresented
	ErrNotActive         = internal.ErrNotActive
	ErrProofInvalid      = internal.ErrProofInvalid
	ErrKeyMismatch       = internal.ErrKeyMismatch
	ErrBrokerUnreachable = internal.ErrBrokerUnreachable
	ErrRateLimited       = internal.ErrRateLimited
	ErrNotASession       = internal.ErrNotASession
)

var DefaultAddressLimit = internal.DefaultAddressLimit

const (
	ProofClockSkew = internal.ProofClockSkew
	ProofLifespan  = internal.ProofLifespan
)

const IntrospectPath = internal.IntrospectPath

func New(options Options) (*Verifier, error) { return internal.New(options) }

func NewGoogleAccount(audience string) *GoogleAccount { return internal.NewGoogleAccount(audience) }

func NewAccountToken(setting, path string) *AccountToken {
	return internal.NewAccountToken(setting, path)
}

func Presented(r *http.Request) (string, bool) { return internal.Presented(r) }

func ReadRequestProof(proof, method, target string) (RequestProof, error) {
	return internal.ReadRequestProof(proof, method, target)
}

func ValidFor(answer Introspection) (time.Duration, error) { return internal.ValidFor(answer) }

func Exhausted(answer Introspection) error { return internal.Exhausted(answer) }

func SessionCaller(answer Introspection) (Caller, error) { return internal.SessionCaller(answer) }

func RetryAfter(err error) (time.Duration, bool) { return internal.RetryAfter(err) }

func RegisterGauges(met *metrics.Registry, prefix, holder string, verifier func() *Verifier) {
	internal.RegisterGauges(met, prefix, holder, verifier)
}
