package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type apiVersion int

const (
	apiV1 apiVersion = 1
	apiV2 apiVersion = 2
)

type mountKey struct{}

type mount struct {
	version apiVersion
	route   *apiRoute
	name    string
	loneCRs loneCRWarner
}

func withMountedRoute(route apiRoute, loneCRs loneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&mount{version: route.Version, route: &route, name: route.Method + " " + route.Pattern, loneCRs: loneCRs}, handler)
}

func withAPIVersion(version apiVersion, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&mount{version: version}, handler)
}

func withMount(served *mount, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), mountKey{}, served)
		handler(w, r.WithContext(apiform.WithLoneCRs(ctx, func(field string) { served.warnOfALoneCR(r, field) })))
	}
}

func requestAPIVersion(r *http.Request) apiVersion {
	if r == nil {
		return apiV1
	}
	return contextAPIVersion(r.Context())
}

func contextAPIVersion(ctx context.Context) apiVersion {
	if served, ok := ctx.Value(mountKey{}).(*mount); ok {
		return served.version
	}
	return apiV1
}

func mountedRoute(ctx context.Context) (*apiRoute, bool) {
	served, ok := ctx.Value(mountKey{}).(*mount)
	if !ok || served.route == nil {
		return nil, false
	}
	return served.route, true
}

func routeName(ctx context.Context) string {
	if served, ok := ctx.Value(mountKey{}).(*mount); ok {
		return served.name
	}
	return ""
}
