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

// IntrospectionCacheExpiresAfter is the latest expiry of an affirmative answer already completed
// at completed: the verifier keeps an answer for its ValidFor from its own send of the
// introspection, and the broker writes no ValidFor above oauthwire.MaxValidFor. A fixture observes
// completion of the listener response that used that answer, not the earlier broker request,
// before waiting until this deadline.
func IntrospectionCacheExpiresAfter(completed time.Time) time.Time {
	return completed.Add(oauthwire.MaxValidFor)
}
