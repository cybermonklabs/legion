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
	CIRun             = internal.CIRun
	Caller            = internal.Caller
	Introspection     = internal.Introspection
	Options           = internal.Options
	Verifier          = internal.Verifier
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

const (
	ProjectScopeNamed     = internal.ProjectScopeNamed
	ProjectScopePerson    = internal.ProjectScopePerson
	ProjectScopeNone      = internal.ProjectScopeNone
	ProjectScopeResults   = internal.ProjectScopeResults
	ProjectScopePublic    = internal.ProjectScopePublic
	ProjectScopeDeploys   = internal.ProjectScopeDeploys
	ProjectScopeConsented = internal.ProjectScopeConsented
)

const (
	ScopeRead                 = internal.ScopeRead
	ScopeResults              = internal.ScopeResults
	ScopeDeploys              = internal.ScopeDeploys
	ScopeApprove              = internal.ScopeApprove
	ScopeLegionStatus         = internal.ScopeLegionStatus
	ScopeIssueCreate          = internal.ScopeIssueCreate
	LegionDaemonSessionPrefix = internal.LegionDaemonSessionPrefix
	ExchangeClientID          = internal.ExchangeClientID
)

func New(options Options) (*Verifier, error) { return internal.New(options) }

func NewAccountToken(setting, path string) *AccountToken {
	return internal.NewAccountToken(setting, path)
}

func Presented(r *http.Request) (string, bool) { return internal.Presented(r) }

func ValidFor(answer Introspection) (time.Duration, error) { return internal.ValidFor(answer) }

func Exhausted(answer Introspection) error { return internal.Exhausted(answer) }

func RetryAfter(err error) (time.Duration, bool) { return internal.RetryAfter(err) }

func RegisterGauges(met *metrics.Registry, prefix, holder string, verifier func() *Verifier) {
	internal.RegisterGauges(met, prefix, holder, verifier)
}
