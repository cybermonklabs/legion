package ciphertest

import (
	"testing"
	"time"

	internal "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

func NewRig(t *testing.T, opts ...Option) *Rig {
	return internal.NewRig(t, opts...)
}

func WithAccessLifetime(d time.Duration) Option {
	return internal.WithAccessLifetime(d)
}

// WithDelegationAccounts selects the broker's synthetic ACME and OTHER registrars.
func WithDelegationAccounts() Option { return internal.WithDelegationAccounts() }

const (
	DelegationProject            = internal.DelegationProject
	DelegationDaemonAccount      = internal.DelegationDaemonAccount
	DelegationOtherDaemonAccount = internal.DelegationOtherDaemonAccount
	DelegationAccount            = internal.DelegationAccount
)
