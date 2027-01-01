//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func routesTakingNoSession(t *testing.T) map[string]bool {
	t.Helper()
	noSession := map[string]bool{}
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}}) {
		if route.Version == core.ApiV2ForTest && route.NoSession {
			noSession[route.Method+" "+route.Pattern] = true
		}
	}
	if len(noSession) == 0 {
		t.Fatal("the route table declares no /api/v2 route that takes no session")
	}
	return noSession
}
