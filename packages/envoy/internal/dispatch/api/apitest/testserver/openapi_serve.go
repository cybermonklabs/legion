//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func RequestServedOpenAPI(t *testing.T, handler http.Handler, query, encoding string, tags []string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, requestkit.OpenAPIV2Path+query, nil, "")
	if encoding != "" {
		request.Header.Set("Accept-Encoding", encoding)
	}
	for _, tag := range tags {
		request.Header.Add("If-None-Match", tag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func ReadServedOpenAPI(t *testing.T, handler http.Handler, query, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	response := RequestServedOpenAPI(t, handler, query, encoding, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s%s with Accept-Encoding %q answered %d, want 200", requestkit.OpenAPIV2Path, query, encoding, response.Code)
	}
	return response
}
