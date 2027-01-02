//go:build testhooks

package sight_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func seedHiddenLabel(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	const label = "planted37label"
	f.Plant(label, "a label", f.Hidden.Issue)
	labeled := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+f.Hidden.Issue,
		map[string]any{"labels": []string{apitest.SightHidden + "-label", label}}, "alice")
	apitest.WantStatus(t, "label HIDDEN's issue", labeled, http.StatusOK)
}
