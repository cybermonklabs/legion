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

type GitHubRig = internal.GitHubRig

// NewGitHubRig starts Cipher with its real GitHub minter pointed at a test server.
func NewGitHubRig(t *testing.T, base, appID, owner string, repositories []string) *GitHubRig {
	return internal.NewGitHubRig(t, base, appID, owner, repositories)
}
