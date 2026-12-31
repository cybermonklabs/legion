//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func DeclaredQueryOf(route core.ApiRouteForTest) []string {
	if core.ApiRouteDecodedForTest(route) {
		return DeclaredQueryKeys(route)
	}
	return apitest.QueryTagsOf(core.ApiRouteShapeForTest(route).Params)
}

func RouteProbeBodyValue(route core.ApiRouteForTest) any {
	if route.Method == http.MethodGet {
		return nil
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(RouteProbeBody(route)), &body); err != nil {
		return nil
	}
	return body
}

func FirstBlockOf(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	blocks := apitest.DecodeBody[[]struct {
		ID string `json:"id"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
	if len(blocks) == 0 {
		t.Fatalf("the seeded document %s holds no block", artifactID)
	}
	return blocks[0].ID
}
