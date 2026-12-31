package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func withMountedRoute(route core.ApiRoute, planWrites map[[2]string]bool, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	policy := routeRefusalPolicy(route)
	return withHeldAnswers(route, withMount(&core.Mount{Version: route.Version, Route: &route, Name: route.Method + " " + route.Pattern, LoneCRs: loneCRs,
		Policy: policy, PlanWrite: planWritePolicy(route, planWrites, policy)}, handler))
}

func withMount(served *core.Mount, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		outer, _ := r.Context().Value(core.MountKey{}).(*core.Mount)
		ctx, ended := core.MarkDependencyWrites(context.WithValue(r.Context(), core.MountKey{}, served))
		defer ended()
		ctx = apiform.WithLoneCRs(ctx, func(field string) { served.WarnOfALoneCR(r, field) })
		if served.Policy == nil && (outer == nil || outer.Policy == nil) {
			handler(w, r.WithContext(ctx))
			return
		}
		chosen := served.Policy
		if _, sent := core.GoingWriteCheck(ctx); sent || core.GoingMutation(ctx) != nil {
			chosen = served.PlanWrite
		}
		handler(w, r.WithContext(apirefusal.WithRoutePolicy(ctx, chosen)))
	}
}
