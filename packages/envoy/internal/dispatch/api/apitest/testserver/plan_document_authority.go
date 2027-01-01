//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func (rig TaskWorkflowRig) Class(name string, caller TourCaller) apitest.CredentialClass {
	return apitest.CredentialClass{Name: name, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}), TourRequest{As: caller, Body: body}, "")
	}}
}

// judgedStep judges one request of a route whose path names target alone, and then sends it.
func (rig TaskWorkflowRig) JudgedStep(t *testing.T, as apitest.CredentialClass, route, target string, body map[string]any) (apitest.CapabilityStepForTest, apitest.CallResult) {
	t.Helper()
	method, pattern, _ := strings.Cut(route, " ")
	wildcard := core.PatternWildcards(pattern)[0]
	step := *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{Route: requestkit.RouteMountedAtForTest(api.ServerCapabilityRoutesForTest(rig.Served), method, pattern),
		Path: strings.ReplaceAll(pattern, "{"+wildcard+"}", target), Values: core.StepPathForTest{wildcard: target}})
	if body != nil {
		var err error
		if (*requestkit.PlannedStepBodyForTest(&step)), err = json.Marshal(body); err != nil {
			t.Fatalf("encode the body of %s: %v", route, err)
		}
	}
	twin := &BrokerTokenRig{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}
	judged := DirectStepAdvice(t, twin, as, step).Step
	answered := ServeRawPairCall(t, twin, as, step)
	return *judged, apitest.CallResult{Status: answered.Status, Code: answered.Code, Body: answered.Body}
}
