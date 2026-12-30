package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
)

// dispatchRouteRig is the rig the Dispatch feed tests run on: the listener rig, its cold listener
// behind the broker-token auth that roleRouteListener builds and served over HTTP with a watch on
// each send, and a Dispatch server on its own migrated database whose intents relay through the
// warm listener.
type dispatchRouteRig struct {
	*listenerRig
	database *dispatchstore.Store
	dispatch http.Handler
	issuer   clusterIssuer
	listener http.Handler
	url      string
	sends    *sendWatch
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
}

func newRoleRouteRig(t *testing.T, configureRelay ...func(*sessionRelays)) *dispatchRouteRig {
	t.Helper()
	base := newListenerRig(t, nil, configureRelay...)
	listener, issuer, broker, caller := roleRouteListener(t, base)
	sends := &sendWatch{}
	server := httptest.NewServer(sends.wrap(listener))
	t.Cleanup(server.Close)
	rig := &dispatchRouteRig{
		listenerRig: base, database: migratedDispatchDatabase(t),
		issuer: issuer, listener: listener, url: server.URL, sends: sends, broker: broker, caller: caller,
	}
	tokenFile := accountTokenFile(t, issuer.token(t, rigDispatchPrincipal))
	rig.dispatch = roleRouteDispatchMux(t, rig.database, server.URL, base.warm.client, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, tokenFile)
	})
	return rig
}

// tried reports whether the relay has acted on a delivery: it left pending or was tried at least once.
func tried(try relayTry) bool { return try.attempt.State != "pending" || try.tries > 0 }

func (rig *dispatchRig) asSession(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
}
