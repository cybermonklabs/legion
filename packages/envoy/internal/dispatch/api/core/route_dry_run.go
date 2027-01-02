package core

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AsksDryRun reports whether r asks route for a dry run: its query can be read and holds
// routing.DryRunKey once, as true. Every other request is the write, so that no token which may only
// compute reaches the write by another word for true.
func (route ApiRoute) AsksDryRun(r *http.Request) bool {
	query, err := url.ParseQuery(r.URL.RawQuery)
	return err == nil && route.DryRuns && slices.Equal(query[routing.DryRunKey], []string{"true"})
}

// ForDryRuns is route as the server serves its dry runs: a computation that a token which may only
// compute can ask for, and that stores nothing, names no write's recipients and keeps no answer. It reads
// the same pool as the write.
func (route ApiRoute) ForDryRuns() ApiRoute {
	route.StoresNothing, route.DelegationRead = true, true
	route.NoRequestKey, route.RequiresRequestKey = true, false
	return route
}

// ServesDryRuns reports whether route is a ForDryRuns. No route that stores nothing may state DryRuns.
func (route ApiRoute) ServesDryRuns() bool { return route.DryRuns && route.StoresNothing }
