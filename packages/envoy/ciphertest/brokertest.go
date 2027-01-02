package ciphertest

import (
	"crypto/ecdsa"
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

type GitHubRig = internal.GitHubRig

// NewGitHubRig starts Cipher with its real GitHub App minter pointed at a test server.
func NewGitHubRig(t *testing.T, base, appID, owner string, repositories []string) *GitHubRig {
	return internal.NewGitHubRig(t, base, appID, owner, repositories)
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
