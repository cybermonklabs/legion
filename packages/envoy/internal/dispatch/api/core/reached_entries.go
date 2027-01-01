package core

import (
	"context"
	"net/http"
)

type reachedEntriesKey struct{}

// ReachOnly gives handler, the handler of a route with cases, the entries that a request may reach,
// each under its method and pattern. The switch of the route answers a request for another one as
// an address that is not served.
func ReachOnly(entries map[string]bool, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(context.WithValue(r.Context(), reachedEntriesKey{}, entries)))
	}
}

// ReachesEntry reports whether the request may reach entry: each one may, but for a request that
// came through ReachOnly.
func ReachesEntry(ctx context.Context, entry ApiRoute) bool {
	entries, held := ctx.Value(reachedEntriesKey{}).(map[string]bool)
	return !held || entries[entry.Method+" "+entry.Pattern]
}
