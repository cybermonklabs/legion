package ciphertest

import (
	"crypto/ecdsa"
	"net/url"
	"testing"
	"time"

	internal "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type Rig = internal.Rig

type Option = internal.Option

type Introspection = oauthwire.Introspection

const DaemonAccount = internal.DaemonAccount

const ExchangeRolesAccount = internal.ExchangeRolesAccount

const DaemonExchangeAccount = internal.DaemonExchangeAccount

const ExchangePerson = internal.ExchangePerson

const ExchangeAccount = internal.ExchangeAccount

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

type (
	DelegationRig = internal.DelegationRig
	TokenResponse = internal.TokenResponse
)

const (
	DelegationPerson         = internal.DelegationPerson
	DelegationServiceAccount = internal.DelegationServiceAccount
)

func NewDelegationRig(t *testing.T, opts ...Option) *DelegationRig {
	return internal.NewDelegationRig(t, opts...)
}

func PodExchangeForm(token, session string) url.Values {
	return internal.PodExchangeForm(token, session)
}

func NewSigningKey(t *testing.T) *ecdsa.PrivateKey {
	return internal.NewSigningKey(t)
}

func TokenForm(t *testing.T, baseURL string, key *ecdsa.PrivateKey, form url.Values) TokenResponse {
	return internal.TokenForm(t, baseURL, key, form)
}

// ProfileNameRefused is why the broker holds no profile of this name, and nil where it can hold one.
func ProfileNameRefused(name string) error {
	_, err := policy.NameToSlug(name)
	return err
}
