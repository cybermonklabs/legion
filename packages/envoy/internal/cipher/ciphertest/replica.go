package ciphertest

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Replica starts a second broker process beside this Rig's, on its database and with its wiring,
// as a second replica of one Deployment or the same pod after a restart does, and answers that
// replica's base URL. Where the Rig was built WithDispatchAccess, the replica's token exchange and
// hold gate read a Dispatch client of their own: the same Dispatch, account and clock, but none of
// the answers the Rig's client read, so the replica's first read of each project is its own, as a
// process that has just started knows nothing it did not read; that client keeps what it reads in
// the Rig's store, as main's does, and the replica's enrollment and request decisions read the
// Rig's client. Its provider shares the store's signing secret and every other option the Rig's
// was built with, so it serves every login and token of the Rig's and reads the same fences; its
// own URL is the address its token endpoint holds a DPoP proof to, so a proof sent to it names
// that URL.
func (r *Rig) Replica(t *testing.T) string {
	t.Helper()
	options := slices.Clone(r.providerOptions)
	deps := r.deps
	if r.dispatch != nil {
		client := projectaccess.New(r.dispatch.baseURL, r.dispatch.account, nil)
		if r.dispatch.now != nil {
			client.UseClock(r.dispatch.now)
		}
		// A registry of its own: each counter is registered once on a registry, and the replica's
		// are its process's own.
		registry := metrics.New()
		client.Keep(r.Store, slog.Default(), registry)
		gate := hold.New(hold.Config{Access: client, Log: slog.Default(), Metrics: registry, Now: r.dispatch.now, RequireDeadline: r.holdRequiresDeadline})
		options = append(options, func(c *providerConfig) {
			c.projectAccess = client
			c.hold = gate
		})
		deps.Hold = gate
	}
	provider := NewOAuthProvider(t, r.Store, r.podIssuer, options...)
	logins := *r.deps.MachineLogin
	logins.OAuth = provider
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	deps.PublicURL = srv.URL
	deps.OAuth, deps.MachineLogin, deps.DeviceLogin, deps.TokenHooks = provider, &logins, logins.LoginDevice, logins.TokenHooks()
	api.Register(mux, deps)
	return srv.URL
}
