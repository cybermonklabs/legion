package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func withMountedRoute(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	policy := routeRefusalPolicy(route)
	return withHeldAnswers(route, requestkit.WithMount(&core.Mount{Version: route.Version, Route: &route, Name: route.Method + " " + route.Pattern, LoneCRs: loneCRs,
		Policy: policy, PlanWrite: planWritePolicy(route, policy)}, handler))
}
