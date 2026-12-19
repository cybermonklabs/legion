package api

import (
	"cmp"
	"net/http"
	"slices"
)

// MountedRoute is one (method, pattern) a Dispatch process mounts on its API port: the pattern
// the mount was registered under, which is the route its request line and its series name.
type MountedRoute struct {
	// Method is the method the mount takes, and "" for a mount that takes every method (the
	// GitHub proxy and the web app's files).
	Method  string
	Pattern string
	// Workload is whether the mount serves the work of Dispatch's clients: a route of the API at
	// either version, a websocket, a sign-in route or the GitHub proxy. The probes, /metrics, the
	// web app's files, dev sign-in mode's route and the test hooks are no workload.
	Workload bool
}

// DeclaredRoutes is every (method, pattern) a Dispatch process mounts, sorted by pattern and then
// method. The route table is read from what register mounts it from (routes()): each route file's
// declaration and each /api/v2 row at every version it serves, and the test hooks, which register
// mounts under Deps.TestHooksEnabled, read as the difference between the table with them and
// without them, as openAPIHookRoutes reads them. A route added to the table is in this list with
// no edit here. The mounts outside the table are listed once below, each naming where it is
// mounted.
func DeclaredRoutes() []MountedRoute {
	served := map[string]bool{}
	var out []MountedRoute
	for _, route := range (&server{}).routes() {
		served[route.Method+" "+route.Pattern] = true
		out = append(out, MountedRoute{Method: route.Method, Pattern: route.Pattern, Workload: true})
	}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if !served[route.Method+" "+route.Pattern] {
			out = append(out, MountedRoute{Method: route.Method, Pattern: route.Pattern})
		}
	}
	out = append(out,
		// register mounts the live socket beside the table.
		MountedRoute{Method: http.MethodGet, Pattern: liveSocketPattern, Workload: true},
		// register mounts the document websocket beside the table under its own constant, when
		// Deps.Docs serves websockets, as the process's document service does.
		MountedRoute{Method: http.MethodGet, Pattern: "/ws/doc/{room}", Workload: true},
		// internal/dispatch/routes/mounted_paths.go, the router's mounts: the sign-in routes, the
		// GitHub account link's start, callback and completion, the browser's CSP reports and RUM
		// forward, and the GitHub proxy, mounted at githubapi.Prefix, a package that imports this
		// one.
		MountedRoute{Method: http.MethodGet, Pattern: "/auth/start", Workload: true},
		MountedRoute{Method: http.MethodGet, Pattern: "/auth/callback", Workload: true},
		MountedRoute{Method: http.MethodPost, Pattern: "/auth/logout", Workload: true},
		MountedRoute{Method: http.MethodGet, Pattern: "/auth/whoami", Workload: true},
		MountedRoute{Method: http.MethodPost, Pattern: "/auth/github/start", Workload: true},
		MountedRoute{Method: http.MethodGet, Pattern: "/auth/github/callback", Workload: true},
		MountedRoute{Method: http.MethodGet, Pattern: "/auth/github/complete", Workload: true},
		MountedRoute{Method: http.MethodPost, Pattern: "/auth/github/complete", Workload: true},
		MountedRoute{Method: http.MethodPost, Pattern: "/api/csp-reports", Workload: true},
		MountedRoute{Method: http.MethodPost, Pattern: "/api/v2/rum/forward", Workload: true},
		MountedRoute{Pattern: "/api/github/rest/", Workload: true},
		// internal/dispatch/routes/mounted_paths.go: dev sign-in mode's route, mounted only in
		// that mode, and the web app's files (staticHandler), which write no request line.
		MountedRoute{Method: http.MethodGet, Pattern: "/auth/_dev/signin"},
		MountedRoute{Pattern: "/"},
		// cmd/dispatch/mounted_paths.go, mounted by dispatchHandler: the probes and the metrics,
		// mounted above the router.
		MountedRoute{Method: http.MethodGet, Pattern: "/healthz"},
		MountedRoute{Method: http.MethodGet, Pattern: "/livez"},
		MountedRoute{Method: http.MethodGet, Pattern: "/metrics"},
	)
	slices.SortFunc(out, func(left, right MountedRoute) int {
		return cmp.Or(cmp.Compare(left.Pattern, right.Pattern), cmp.Compare(left.Method, right.Method))
	})
	return out
}
