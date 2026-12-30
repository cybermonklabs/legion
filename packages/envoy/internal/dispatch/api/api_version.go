package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type apiVersion int

const (
	apiV1 apiVersion = 1
	apiV2 apiVersion = 2
)

type mountKey struct{}

type mount struct {
	version   apiVersion
	route     *apiRoute
	name      string
	loneCRs   loneCRWarner
	policy    *apirefusal.RoutePolicy
	planWrite *apirefusal.RoutePolicy
}

func withMountedRoute(route apiRoute, loneCRs loneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	policy := routeRefusalPolicy(route)
	mounted := withMount(&mount{version: route.Version, route: &route, name: route.Method + " " + route.Pattern, loneCRs: loneCRs,
		policy: policy, planWrite: planWritePolicy(route, policy)}, handler)
	hold := heldV2Answers
	if hold == nil || route.refusalForm() != apirefusal.V2Problem {
		return mounted
	}
	return func(w http.ResponseWriter, r *http.Request) {
		held, end := hold(w, r, route)
		defer end()
		mounted(held, r)
	}
}

var heldV2Answers func(w http.ResponseWriter, r *http.Request, route apiRoute) (http.ResponseWriter, func())

func withAPIVersion(version apiVersion, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&mount{version: version}, handler)
}

func withMount(served *mount, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		outer, _ := r.Context().Value(mountKey{}).(*mount)
		ctx := context.WithValue(r.Context(), mountKey{}, served)
		if served.policy == nil && (outer == nil || outer.policy == nil) {
			handler(w, r.WithContext(ctx))
			return
		}
		chosen := served.policy
		if goingMutation(ctx) != nil {
			chosen = served.planWrite
		}
		handler(w, r.WithContext(apirefusal.WithRoutePolicy(ctx, chosen)))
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

func (version apiVersion) refusalForm() apirefusal.Form {
	if version == apiV2 {
		return apirefusal.V2
	}
	return apirefusal.V1
}

func (route apiRoute) refusalForm() apirefusal.Form {
	if route.Version == apiV2 && route.RefusalForm == RefusalProblem {
		return apirefusal.V2Problem
	}
	return route.Version.refusalForm()
}

func requestRefusalForm(r *http.Request) apirefusal.Form {
	if r == nil {
		return apirefusal.V1
	}
	served, ok := r.Context().Value(mountKey{}).(*mount)
	switch {
	case !ok:
		return apirefusal.V1
	case served.route != nil:
		return served.route.refusalForm()
	}
	return served.version.refusalForm()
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
