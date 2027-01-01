//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{Store: database, EnvoyURL: RosterListenerURL(t, roster), Clock: clocktest.Held()})
	return handler, database, served
}

func RosterListenerURL(t *testing.T, roster *apitest.FakeRoster) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.Lookups.Add(1)
		if roster.Down.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if roster.Refilling.Load() {
			AnswerListRefilling(w, "7")
			return
		}
		roster.Mu.Lock()
		rows := make([]map[string]any, 0, len(roster.Sessions))
		for id, roles := range roster.Sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles})
		}
		roster.Mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}
