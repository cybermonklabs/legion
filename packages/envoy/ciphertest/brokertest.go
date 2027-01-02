package ciphertest

import (
	"net/url"
	"testing"
	"time"

	internal "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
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

type DelegationRig = internal.DelegationRig

func NewDelegationRig(t *testing.T, opts ...Option) *DelegationRig {
	return internal.NewDelegationRig(t, opts...)
}

func PodExchangeForm(token, session string) url.Values {
	return internal.PodExchangeForm(token, session)
}

// ProfileNameRefused is why the broker holds no profile of this name, and nil where it can hold one.
func ProfileNameRefused(name string) error {
	_, err := policy.NameToSlug(name)
	return err
}
