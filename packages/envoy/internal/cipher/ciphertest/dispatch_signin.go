package ciphertest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
)

func WithoutDispatchSignIn() Option {
	return func(c *rigConfig) { c.dispatchSignInOff = true }
}

func (r *Rig) ReplicaWithoutDispatchSignIn(t *testing.T) string {
	t.Helper()
	options := append(slices.Clone(r.providerOptions), func(c *providerConfig) { c.dispatchSignIn = false })
	provider := NewOAuthProvider(t, r.Store, r.podIssuer, options...)
	logins := *r.deps.MachineLogin
	logins.OAuth = provider
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	deps := r.deps
	deps.PublicURL = srv.URL
	deps.OAuth, deps.MachineLogin, deps.DeviceLogin, deps.TokenHooks = provider, &logins, logins.LoginDevice, logins.TokenHooks()
	api.Register(mux, deps)
	return srv.URL
}
