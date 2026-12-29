package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// TestANestedMountIsHeldToItsOwnPolicyInItsLayersScope: a route served from inside another route's
// handler, as the command bar's undo serves its nested write (serveGoingWrite), is held to its own
// policy, in its layers' scope until its own handler is marked. A code its layers declare and its
// handler does not is no violation, a code it declares nowhere is reported in the layers' scope,
// and a mount with no policy holds its route to none, not to the outer route's.
func TestANestedMountIsHeldToItsOwnPolicyInItsLayersScope(t *testing.T) {
	t.Parallel()
	ignore := func(apirefusal.Violation) {}
	outer := &apirefusal.RoutePolicy{
		Route: "GET /api/v2/outer", HandlerCodes: apicode.NewSet(apicode.InternalError),
		LayerCodes: apicode.NewSet(), CheckLayer: true, Report: ignore,
	}
	inner := &apirefusal.RoutePolicy{
		Route: "POST /api/v2/inner", HandlerCodes: apicode.NewSet(apicode.InternalError),
		LayerCodes: apicode.NewSet(apicode.OriginRefused), CheckLayer: true, Report: ignore,
	}
	for _, row := range []struct {
		name   string
		policy *apirefusal.RoutePolicy
		code   apicode.Code
		want   []apirefusal.Violation
	}{
		{"a code the nested route's layers declare", inner, apicode.OriginRefused, nil},
		{"a code the nested route declares nowhere", inner, apicode.PriorityInput, []apirefusal.Violation{{
			Route: inner.Route, Scope: apirefusal.ScopeLayer, Code: apicode.PriorityInput, Detail: "the code is not declared by its route",
		}}},
		{"a nested mount with no policy", nil, apicode.PriorityInput, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var heard []apirefusal.Violation
			nested := withMount(&mount{version: apiV2, policy: row.policy}, func(w http.ResponseWriter, r *http.Request) {
				apirefusal.Write(w, r, apirefusal.V2, row.code, "m")
			})
			served := withMount(&mount{version: apiV2, policy: outer}, withinHandlerScope(func(w http.ResponseWriter, r *http.Request) {
				nested(w, r.WithContext(apirefusal.WithViolationReport(r.Context(), func(v apirefusal.Violation) { heard = append(heard, v) })))
			}))
			served(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/outer", nil))
			if !reflect.DeepEqual(heard, row.want) {
				t.Errorf("the nested write of %s reported %+v, want %+v", row.code, heard, row.want)
			}
		})
	}
}

func TestRemainingV2RoutesAnswerProblems(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	for _, row := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, ""},
		{http.MethodGet, "/broadcasts"},
		{http.MethodPost, "/broadcasts"},
		{http.MethodGet, "/broadcasts/00000000-0000-0000-0000-000000000001"},
		{http.MethodPost, "/definitions"},
		{http.MethodGet, "/definitions/00000000-0000-0000-0000-000000000001"},
		{http.MethodGet, "/definitions/00000000-0000-0000-0000-000000000001/stream"},
		{http.MethodGet, "/events"},
		{http.MethodGet, "/events/pages"},
		{http.MethodGet, "/lens-kinds"},
		{http.MethodGet, "/lenses"},
		{http.MethodGet, "/limit-set"},
		{http.MethodGet, "/members"},
		{http.MethodPut, "/members/alice@example.test"},
		{http.MethodGet, "/openapi"},
		{http.MethodGet, "/priorities"},
		{http.MethodPost, "/priorities"},
		{http.MethodDelete, "/priorities/absent"},
		{http.MethodPatch, "/priorities/absent"},
		{http.MethodGet, "/priorities/absent/acts"},
		{http.MethodGet, "/request-keys/absent/received"},
		{http.MethodGet, "/server-processes"},
		{http.MethodGet, "/source-maps/absent"},
		{http.MethodGet, "/users"},
	} {
		t.Run(row.method+" "+row.path, func(t *testing.T) {
			response := dispatchRequest(t, handler, row.method, "/api/v2"+row.path+"?unknown_parameter=1", nil, "alice")
			body := decodeBody[struct {
				Type   string `json:"type"`
				Title  string `json:"title"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
				Code   string `json:"code"`
				Error  string `json:"error"`
			}](t, response)
			if response.Code < 400 || response.Header().Get("Content-Type") != "application/problem+json" ||
				body.Status != response.Code || body.Type == "" || body.Title == "" || body.Code == "" ||
				body.Error == "" || body.Detail != body.Error {
				t.Errorf("refusal = %d %s %s, want a problem describing the refusal",
					response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
		})
	}
	for _, path := range []string{"/api/v1/broadcasts", "/api/v2/agents"} {
		response := dispatchRequest(t, handler, http.MethodGet, path+"?unknown_parameter=1", nil, "")
		if response.Code < 400 || response.Header().Get("Content-Type") != "application/json" {
			t.Errorf("unswitched %s = %d %s %s, want a plain refusal",
				path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
		}
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2", nil, "alice")
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		t.Errorf("the index = %d %s, want its successful JSON answer", response.Code, response.Body.String())
	}
}
