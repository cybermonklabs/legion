package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func withMountedRoute(route core.ApiRoute, planWrites map[[2]string]bool, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	policy := routeRefusalPolicy(route)
	return withHeldAnswers(route, requestkit.WithMount(&core.Mount{Version: route.Version, Route: &route, Name: route.Method + " " + route.Pattern, LoneCRs: loneCRs,
		Policy: policy, PlanWrite: planWritePolicy(route, planWrites, policy)}, handler))
}
