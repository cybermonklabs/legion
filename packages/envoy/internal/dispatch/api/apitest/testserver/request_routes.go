//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// BesideRequests is register for a server that has a request pool beside its store, which open opens: storetest.Request with
// row security on, storetest.RequestAsReleased with it off. Each transaction that one of its routes runs there reports its
// database role to the RequestRoles that roles answers when the request comes.
func BesideRequests(t *testing.T, roles func() *storetest.RequestRoles, open func(testing.TB, *store.Store) *store.Store, register RegisterServer) RegisterServer {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		t.Helper()
		deps.Requests = open(t, deps.Store)
		return register(watchedRoutes{mux, roles}, lifetime, deps)
	}
}

type watchedRoutes struct {
	api.RouteMux
	roles func() *storetest.RequestRoles
}

func (routes watchedRoutes) Handle(pattern string, handler http.Handler) {
	routes.RouteMux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(routes.roles().Watch(r.Context(), pattern)))
	}))
}

func (routes watchedRoutes) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	routes.Handle(pattern, http.HandlerFunc(handler))
}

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
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, AnsweredBy(route, answer, seeing)))
	}
	return mux
}

// AnsweredBy is route with the handler of answer, the same row on another server, and with its two checks of a kept
// answer, each on what seeing makes of the request. A route with cases takes them for the entry of each case.
func AnsweredBy(route, answer core.ApiRoute, seeing func(*http.Request) *http.Request) core.ApiRoute {
	if route.HasCases() {
		route.Entries = slices.Clone(route.Entries)
		for index := range route.Entries {
			entry := &route.Entries[index]
			entry.Route = AnsweredBy(entry.Route, answer.Entries[index].Route, seeing)
		}
		return route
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
	return route
}
