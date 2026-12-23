package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// apiVersion is the version of the API a route is mounted under, which decides the name and the
// status a refusal code answers with (a Code of package apicode). The version reaches the error writers on
// the request's context, which the layers of a route hand on: a ResponseWriter cannot carry
// it, since the keyed layer's keyedAnswer hides the writer beneath it on purpose (request_keys.go).
type apiVersion int

const (
	apiV1 apiVersion = 1
	apiV2 apiVersion = 2
)

// form is the form whose names and statuses version answers a code with (apirefusal.VersionPair):
// /api/v2's for apiV2, and /api/v1's for every other.
func (version apiVersion) form() apirefusal.Form {
	if version == apiV2 {
		return apirefusal.V2
	}
	return apirefusal.V1
}

// mountKey is the request-context key of the *mount a request was served under.
type mountKey struct{}

// mount is what the mount puts on a request's context: the version its route is mounted under,
// and the route itself, so the code behind the route keys a behaviour on the route the request
// reached (R10 of dispatch://INFRA-4071/spec): the route a write's advice
// names in its log lines (routeName), and whose documents a slug is read among
// (loadArtifactForRequest). Helpers that hold a request but not its server also use the server's
// shared caller log and clock here (warnOfALoneCR).
type mount struct {
	version apiVersion
	// route is the route register mounted, and name its full name, "<method> <pattern>"; nil
	// and "" where a test serves a handler under a version alone (withAPIVersion).
	route *apiRoute
	name  string
	// loneCRs warns through the mounting server's log; zero for a version-only test mount.
	loneCRs loneCRWarner
}

// withMountedRoute puts the route, its version and its server's identifier warner on each
// request, with the policy of the codes the route's refusals may carry (apiRoute.refusalPolicy),
// made once when the route is mounted. register wraps every route with it, outermost
// (routeHandler), so the layers of the route and its handler answer for one version, read one
// route and are held to one policy.
func withMountedRoute(route apiRoute, loneCRs loneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&mount{version: route.Version, route: &route, name: route.Method + " " + route.Pattern, loneCRs: loneCRs}, route.refusalPolicy(), handler)
}

// withAPIVersion serves handler with version on the request's context and no route, as a test
// serves a handler of its own under one version. Its refusals are held to no policy.
func withAPIVersion(version apiVersion, handler http.HandlerFunc) http.HandlerFunc {
	return withMount(&mount{version: version}, nil, handler)
}

// withMount serves handler with served on the request's context, and policy on it where there is
// one (apirefusal.WithRoutePolicy).
func withMount(served *mount, policy *apirefusal.RoutePolicy, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), mountKey{}, served)
		if policy != nil {
			ctx = apirefusal.WithRoutePolicy(ctx, policy)
		}
		handler(w, r.WithContext(ctx))
	}
}

// requestAPIVersion is the version the mount put on r, and apiV1 for a request that carries none.
// A nil r is the test hooks' fan-out, which another
// process's notification reaches with no request at all (runTestHook).
func requestAPIVersion(r *http.Request) apiVersion {
	if r == nil {
		return apiV1
	}
	return contextAPIVersion(r.Context())
}

// contextAPIVersion is requestAPIVersion for code that holds the request's context and not the
// request: the version the mount put on ctx, and apiV1 where it put none.
func contextAPIVersion(ctx context.Context) apiVersion {
	if served, ok := ctx.Value(mountKey{}).(*mount); ok {
		return served.version
	}
	return apiV1
}

// refusalForm is the form apirefusal writes a refusal of route in: an RFC 9457 problem on a route
// the rules of /api/v2 bind (v2Bound), /api/v2's ErrorBody on its other mounts - a row OfINFRA979
// marks and a test hook, whose bodies keep that shape - and /api/v1's on every other.
func (route apiRoute) refusalForm() apirefusal.Form {
	switch {
	case route.v2Bound():
		return apirefusal.V2Problem
	case route.Version == apiV2:
		return apirefusal.V2
	}
	return apirefusal.V1
}

// requestRefusalForm is the form a refusal of r is written in, as the mount that served r decides
// (apiRoute.refusalForm): the ErrorBody of the version a test serves a handler under alone
// (withAPIVersion), and /api/v1's for a request no mount served and for the test hooks' fan-out's
// nil r.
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
	case served.version == apiV2:
		return apirefusal.V2
	}
	return apirefusal.V1
}

// mountedRoute is the route the mount served ctx's request by, and false for a request no mount
// served: a websocket, or a handler a test calls under a version alone or directly.
func mountedRoute(ctx context.Context) (*apiRoute, bool) {
	served, ok := ctx.Value(mountKey{}).(*mount)
	if !ok || served.route == nil {
		return nil, false
	}
	return served.route, true
}

// routeName is the full name of the route ctx's request was served by, "<method> <pattern>" as it
// is mounted (`POST /api/v2/issues/{key}/comments`), which a log line of a write names its route
// by; "" for a request no mount served.
func routeName(ctx context.Context) string {
	if served, ok := ctx.Value(mountKey{}).(*mount); ok {
		return served.name
	}
	return ""
}
