//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// RoutesOnRequests mounts the named routes of served with handlers that work on a request store of database. The layers in
// front of them, which decide who calls, stay on the store of served.
func RoutesOnRequests(t *testing.T, database *store.Store, served *api.ServerForTest, names ...string) http.Handler {
	t.Helper()
	return WatchedRoutesOnRequests(t, database, served, nil, names...)
}

// WatchedRoutesOnRequests is RoutesOnRequests, and each transaction of its routes reports its database role to the
// RequestRoles that roles holds when the request comes, so a test can swap in a new one for each state it proves.
func WatchedRoutesOnRequests(t *testing.T, database *store.Store, served *api.ServerForTest, roles *atomic.Pointer[storetest.RequestRoles], names ...string) http.Handler {
	t.Helper()
	deps := served.Deps
	deps.Store = storetest.Request(t, database)
	return routesUnderViewer(t, served, DirectServer(deps), nil, roles, func(route core.ApiRoute) bool {
		return slices.Contains(names, route.Method+" "+route.Pattern)
	})
}

// RoutesUnderViewer mounts the named routes of served with the handlers of answering, whose request pools need the viewer
// of the caller.
func RoutesUnderViewer(t *testing.T, served, answering *api.ServerForTest, names ...string) http.Handler {
	t.Helper()
	return routesUnderViewer(t, served, answering, nil, nil, func(route core.ApiRoute) bool {
		return slices.Contains(names, route.Method+" "+route.Pattern)
	})
}

func routesUnderViewer(t *testing.T, served, answering *api.ServerForTest, rest http.Handler, roles *atomic.Pointer[storetest.RequestRoles], takes func(core.ApiRoute) bool) http.Handler {
	t.Helper()
	answers := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(answering) {
		answers[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	if rest != nil {
		mux.Handle("/", rest)
	}
	for _, route := range api.ServerRoutesForTest(served) {
		if !takes(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		answer := answers[name]
		seeing := func(r *http.Request) *http.Request {
			viewer, err := served.CallerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", name, err)
				return r
			}
			var ctx context.Context = store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			})
			if roles != nil {
				ctx = roles.Load().Watch(ctx, name)
			}
			return r.WithContext(ctx)
		}
		route.Handler = func(w http.ResponseWriter, r *http.Request) { answer.Handler(w, seeing(r)) }
		if authorize := answer.AuthorizeRequestKey; authorize != nil {
			route.AuthorizeRequestKey = func(w http.ResponseWriter, r *http.Request) bool {
				return authorize(w, seeing(r))
			}
		}
		if authorize := answer.AuthorizeStoredSuccess; authorize != nil {
			route.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
				return authorize(w, seeing(r), stored)
			}
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
	}
	return mux
}
