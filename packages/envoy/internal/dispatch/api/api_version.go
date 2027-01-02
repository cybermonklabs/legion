package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func withMountedRoute(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return mountedWith(route, routeRefusalPolicy(route), loneCRs, handler)
}

func mountedWith(route core.ApiRoute, policy *apirefusal.RoutePolicy, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withHeldAnswers(route, requestkit.WithMount(&core.Mount{Version: route.Version, Route: &route, Name: route.Method + " " + route.Pattern, LoneCRs: loneCRs,
		Policy: policy, PlanWrite: planWritePolicy(route, policy)}, handler))
}
