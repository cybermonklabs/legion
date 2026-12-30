package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func withMountedRoute(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&core.Mount{Version: route.Version, Route: &route, Name: route.Method + " " + route.Pattern, LoneCRs: loneCRs}, handler)
}

func withAPIVersion(version core.ApiVersion, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&core.Mount{Version: version}, handler)
}

func withMount(served *core.Mount, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := core.MarkDependencyWrites(context.WithValue(r.Context(), core.MountKey{}, served))
		handler(w, r.WithContext(apiform.WithLoneCRs(ctx, func(field string) { served.WarnOfALoneCR(r, field) })))
	}
}
