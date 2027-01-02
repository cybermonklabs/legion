package requestkit

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func WithMount(served *core.Mount, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		outer, _ := r.Context().Value(core.MountKey{}).(*core.Mount)
		ctx, ended := core.CountDependencyTrees(context.WithValue(r.Context(), core.MountKey{}, served))
		defer ended()
		if served.Route != nil && served.Route.LeavesOutDeleted {
			ctx = access.WithoutDeleted(ctx)
		}
		ctx = apiform.WithLoneCRs(ctx, func(field string) { served.WarnOfALoneCR(r, field) })
		if served.Policy == nil && (outer == nil || outer.Policy == nil) {
			handler(w, r.WithContext(ctx))
			return
		}
		chosen := served.Policy
		if core.GoingMutation(ctx) != nil {
			chosen = served.PlanWrite
		}
		handler(w, r.WithContext(apirefusal.WithRoutePolicy(ctx, chosen)))
	}
}
