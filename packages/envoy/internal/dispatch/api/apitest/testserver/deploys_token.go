//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

func RefusesInProblems(table []core.ApiRouteForTest, method, path string) bool {
	mux := http.NewServeMux()
	for _, route := range table {
		if core.ApiRouteRefusalFormForTest(route) == refusalform.V2Problem {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	_, pattern := mux.Handler(httptest.NewRequest(method, path, nil))
	return pattern != ""
}

func MustDeployRecorderRows(t *testing.T, value string) core.DeployRecorderRows {
	t.Helper()
	rows, err := delivery.ParseDeployRecorderRows(value)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
