//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (rig TaskWorkflowRig) Class(name string, caller TourCaller) apitest.CredentialClass {
	return apitest.CredentialClass{Name: name, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}), TourRequest{As: caller, Body: body}, "")
	}}
}

// SendTo sends one request of a route whose path names target alone.
func (rig TaskWorkflowRig) SendTo(t *testing.T, as apitest.CredentialClass, route, target string, body map[string]any) apitest.CallResult {
	t.Helper()
	method, pattern, _ := strings.Cut(route, " ")
	path := strings.ReplaceAll(pattern, "{"+routing.PatternWildcards(pattern)[0]+"}", target)
	sent := WriteRig{BrokerTokenRig: &BrokerTokenRig{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}}
	if body == nil {
		return sent.SendCall(t, as, method, pattern, path, nil)
	}
	return sent.SendCall(t, as, method, pattern, path, body)
}
