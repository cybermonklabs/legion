//go:build testhooks

package routedrives

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (f *SightFixture) WitnessRunReportRead(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (matched, witnessed bool) {
	t.Helper()
	const run = "/api/v2/issues/{key}/runs/{run}"
	seed := f.RunReport
	worker := seed.Worker
	request := testserver.TourRequest{Path: map[string]string{"run": seed.Receipt.Run}}
	switch route.Pattern {
	case run + "/launches/{number}", "/api/internal/issues/{key}/runs/{run}/launches/{number}":
		worker = seed.Launch.Worker
		request.Path["run"], request.Path["number"] = seed.Launch.Run, "1"
		request.Query = url.Values{"task": {apitest.SightLaunchTask}}
	case run + "/report":
	case run + "/reports/{receipt}", "/api/internal/issues/{key}/runs/{run}/reports/{receipt}":
		request.Path["receipt"] = seed.Receipt.ID
	default:
		return false, false
	}

	read := func(issue string, caller testserver.TourCaller) *httptest.ResponseRecorder {
		request.Path["key"], request.As = issue, caller
		return tour.Send(t, route, request, "")
	}
	visible := read(f.Hidden.Issue, worker)
	empty := read(f.Empty.Issue, worker)
	hidden := read(f.Hidden.Issue, seed.Outsider)
	missing := read(apitest.SightHidden+"-1999999999", seed.Outsider)
	if !testserver.RefusedByTheGate(route, hidden) || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
		!apitest.SightSameHeaders(hidden.Header(), apitest.SightCall{}, missing.Header(), apitest.SightCall{}) {
		t.Errorf("GET %s as the proven outsider: HIDDEN %d %v %s, missing issue %d %v %s; want the same issue 404",
			route.Pattern, hidden.Code, hidden.Header(), hidden.Body.String(), missing.Code, missing.Header(), missing.Body.String())
	}
	if visible.Code != http.StatusOK || empty.Code != http.StatusNotFound || apitest.GateRefusalOf(empty).Code != apicode.RunReportMissing.Name() {
		t.Errorf("GET %s as the proven worker: HIDDEN %d %s, EMPTY %d %s; want 200 and 404 %s",
			route.Pattern, visible.Code, visible.Body.String(), empty.Code, empty.Body.String(), apicode.RunReportMissing.Name())
		return true, false
	}
	if request.Query != nil {
		if got := apitest.DecodeBody[report.TaskLaunchEligibility](t, visible); !got.Eligible {
			t.Errorf("GET %s returned %s, want the bound launch to be eligible", route.Pattern, visible.Body.String())
			return true, false
		}
	} else if got := apitest.DecodeBody[report.Receipt](t, visible); !reflect.DeepEqual(got, seed.Receipt) {
		t.Errorf("GET %s returned %+v, want HIDDEN's exact receipt %+v", route.Pattern, got, seed.Receipt)
		return true, false
	}
	return true, true
}
