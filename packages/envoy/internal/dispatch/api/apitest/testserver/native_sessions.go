//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// NativeDirectory is the EnvoyDirectory of a server at DISPATCH_SESSION_DELIVERY=envoy and
// DISPATCH_NATIVE_FOLLOWERS=on, over sessions.
func NativeDirectory(sessions *apitest.NativeSessions) func(*envoy.Client) envoy.Directory {
	return Direct(sessions.Sessions(), nil, nil, envoy.WithNativeFollowers(true))
}

// NativeServer is a server over NativeDirectory. Each of its reads asks Envoy again.
func NativeServer(t *testing.T, sessions *apitest.NativeSessions) http.Handler {
	t.Helper()
	listener := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, listener.Close)
	handler, _, _, served := NewRegisteredTestServer(t, TestServerOptions{
		EnvoyURL: listener.URL, EnvoyDirectory: NativeDirectory(sessions),
	})
	rosters := api.ServerRostersForTest(served)
	*core.RosterCacheTtlForTest(rosters), *core.RosterCacheSilenceTTLForTest(rosters) = 0, 0
	return handler
}
