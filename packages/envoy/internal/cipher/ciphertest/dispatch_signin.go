package ciphertest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
)

func WithoutDispatchSignIn() Option {
	return func(c *rigConfig) { c.dispatchSignInOff = true }
}

// ReplicaWithoutDispatchSignIn starts a second broker beside this Rig's, on its database and with
// its wiring but with BROKER_DISPATCH_SIGNIN unset, as the setting's rollback leaves replicas of
// both while it rolls, and answers that replica's base URL. Its provider shares the store's
// signing secret, so it serves every login and token of the Rig's, and its machine-login service
// holds the Rig's URL as the audience a login's request object names; its own URL is the address
// its token endpoint holds a DPoP proof to, so a proof sent to it names that URL. Every step of a
// Dispatch sign-in it is asked, an approval, a device code grant, a refresh and a trade, is
// refused DISPATCH_SIGNIN_OFF.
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
