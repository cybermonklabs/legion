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

func (tour *RouteTour) MakePrivateToItsWriter(t *testing.T, project string) {
	t.Helper()
	apitest.MakeProjectPrivateTo(t, tour.Database, api.ServerDepsForTest(tour.Served).Events, project, apitest.BrokerTestPerson)
}

func (rig CloseRig) MakePrivate(t *testing.T, caller TourCaller) {
	t.Helper()
	rig.MakePrivateToItsWriter(t, rig.Project)
	apitest.WantStatus(t, "read the private project's issue by a credential that lists the project and whose person owns it", rig.Send(t, http.MethodGet, "", caller, nil), http.StatusOK)
}

func (rig CloseRig) Send(t *testing.T, method, path string, caller TourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: "/api/v2/issues/" + rig.Issue + path}}), TourRequest{As: caller, Body: body}, ""))
}

func (rig CloseRig) Worker(t *testing.T, session string) TourCaller {
	t.Helper()
	return TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: apitest.TourIssue{Key: rig.Issue}, Daemon: rig.Daemon}.Worker(t, session)
}
