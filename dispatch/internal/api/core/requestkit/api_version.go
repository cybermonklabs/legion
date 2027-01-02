package requestkit

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
)

func WithMount(served *core.Mount, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		outer, _ := r.Context().Value(core.MountKey{}).(*core.Mount)
		ctx, ended := core.CountDependencyTrees(context.WithValue(r.Context(), core.MountKey{}, served))
		defer ended()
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
