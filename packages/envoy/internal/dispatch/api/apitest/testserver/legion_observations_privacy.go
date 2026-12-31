//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func ReadObservationsAs(t *testing.T, rig *PrivateProjectRig, version, query string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/" + version + "/projects/" + apitest.BrokerTestProject + "/legion/observations?from=2026-12-20T08:00:00Z&to=2026-12-20T10:00:00Z" + query
	return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
}
