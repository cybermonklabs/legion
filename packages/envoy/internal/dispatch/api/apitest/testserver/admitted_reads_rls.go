//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (rig CloseRig) HideFrom(t *testing.T, caller TourCaller) {
	t.Helper()
	apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, rig.Project, "bob")
	apitest.WantStatus(t, "hide the issue from a read by the credential that lists its project", rig.Send(t, http.MethodGet, "", caller, nil), http.StatusNotFound)
}

func (rig CloseRig) Send(t *testing.T, method, path string, caller TourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: "/api/v2/issues/" + rig.Issue + path}}), TourRequest{As: caller, Body: body}, ""))
}

func (rig CloseRig) Worker(t *testing.T, session string) TourCaller {
	t.Helper()
	return TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: apitest.TourIssue{Key: rig.Issue}, Daemon: rig.Daemon}.Worker(t, session)
}
