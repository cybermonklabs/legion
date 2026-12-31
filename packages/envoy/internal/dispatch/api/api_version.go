package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func withMountedRoute(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	policy := routeRefusalPolicy(route)
	mounted := requestkit.WithMount(&core.Mount{Version: route.Version, Route: &route, Name: route.Method + " " + route.Pattern, LoneCRs: loneCRs,
		Policy: policy, PlanWrite: planWritePolicy(route, policy)}, handler)
	hold := requestkit.HeldV2Answers
	if hold == nil || route.RefusalFormForAPI() != apirefusal.V2Problem {
		return mounted
	}
	return func(w http.ResponseWriter, r *http.Request) {
		held, end := hold(w, r, route)
		defer end()
		mounted(held, r)
	}
}
