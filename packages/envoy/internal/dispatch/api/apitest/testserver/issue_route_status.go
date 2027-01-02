//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RouteStatusServer(t *testing.T, roster *apitest.FakeRoster) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, served := CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	return handler, database
}

func CachedRouteStatusServer(t *testing.T, roster *apitest.FakeRoster) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	return CachedRouteStatusServerOn(t, roster, nil)
}

func CachedRouteStatusServerOn(t *testing.T, roster *apitest.FakeRoster, database *store.Store) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{Store: database, EnvoyURL: roster.On(t).URL, Clock: clocktest.Held()})
	return handler, database, served
}
