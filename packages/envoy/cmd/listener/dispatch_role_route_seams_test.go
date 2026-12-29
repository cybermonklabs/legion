package main

import (
	"net/http"
	"testing"

	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func useDispatchPrincipal(d *listenerDeps, principal string) {
	d.dispatchPrincipal = principal
}

func presentAccountToken(input *dispatchapi.DepsInput, tokenFile string) {
	input.EnvoyAccountTokenFile = tokenFile
}

func dispatchsListener(t *testing.T, d *listenerDeps, routes http.Handler) (http.Handler, string) {
	t.Helper()
	useDispatchPrincipal(d, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	listener := apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "listener auth")}, routes)
	return listener, accountTokenFile(t, issuer.token(t, rigDispatchPrincipal))
}
