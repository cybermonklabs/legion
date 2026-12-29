package ciphertest

import (
	"testing"
	"time"

	internal "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type Rig = internal.Rig

type Option = internal.Option

type Introspection = oauthwire.Introspection

const DaemonAccount = internal.DaemonAccount

const ExchangeRolesAccount = internal.ExchangeRolesAccount

const DaemonExchangeAccount = internal.DaemonExchangeAccount

const OtherProjectAccount = internal.OtherProjectAccount

const (
	OtherProject        = internal.OtherProject
	OtherProjectSession = internal.OtherProjectSession
)

const ExchangeProject = internal.ExchangeProject

const (
	DelegationProject            = internal.DelegationProject
	DelegationAccount            = internal.DelegationAccount
	DelegationDaemonPerson       = internal.DelegationDaemonPerson
	DelegationDaemonAccount      = internal.DelegationDaemonAccount
	DelegationOtherAccount       = internal.DelegationOtherAccount
	DelegationOtherDaemonAccount = internal.DelegationOtherDaemonAccount
)

type DelegationSubject = internal.DelegationSubject

func WithDelegationAccounts() Option {
	return internal.WithDelegationAccounts()
}

func NewRig(t *testing.T, opts ...Option) *Rig {
	return internal.NewRig(t, opts...)
}

func WithAccessLifetime(d time.Duration) Option {
	return internal.WithAccessLifetime(d)
}

// Principal is the principal that Dispatch and the Envoy listener read off a broker session
// token's introspection, which a listener's successors answer names for the session that
// replaced another.
func Principal(answer Introspection) (string, error) {
	caller, err := ciphertoken.SessionCaller(answer)
	if err != nil {
		return "", err
	}
	return caller.Principal(), nil
}
