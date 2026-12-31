//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func RefusesInProblems(table []core.ApiRouteForTest, method, path string) bool {
	mux := http.NewServeMux()
	for _, route := range table {
		if core.ApiRouteRefusalFormForTest(route) == apirefusal.V2Problem {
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
