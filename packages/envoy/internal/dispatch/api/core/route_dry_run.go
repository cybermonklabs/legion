package core

import (
	"net/http"
	"net/url"
	"slices"
)

// AsksDryRun reports whether r asks route for a dry run: its query can be read and holds the route's
// DryRunKey once, as true. Every other request is the write, so that no token which may only compute
// reaches the write by another word for true.
func (route ApiRoute) AsksDryRun(r *http.Request) bool {
	query, err := url.ParseQuery(r.URL.RawQuery)
	return err == nil && route.DryRunKey != "" && slices.Equal(query[route.DryRunKey], []string{"true"})
}

// ForDryRuns is route as the server serves its dry runs: a computation that a token which may only
// compute can ask for, and that stores nothing, names no write's recipients and keeps no answer. It reads
// the same pool as the write.
func (route ApiRoute) ForDryRuns() ApiRoute {
	route.StoresNothing, route.DelegationRead = true, true
	route.NoRequestKey, route.RequiresRequestKey = true, false
	return route
}

// ServesDryRuns reports whether route is a ForDryRuns. No route that stores nothing may state a DryRunKey.
func (route ApiRoute) ServesDryRuns() bool { return route.DryRunKey != "" && route.StoresNothing }
