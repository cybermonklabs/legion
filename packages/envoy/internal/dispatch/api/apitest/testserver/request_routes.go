//go:build testhooks

package testserver

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// RoutesOnRequests mounts the named routes of served with handlers that work on a request store of database. The layers in
// front of them, which decide who calls, stay on the store of served.
func RoutesOnRequests(t *testing.T, database *store.Store, served *api.ServerForTest, names ...string) http.Handler {
	t.Helper()
	deps := served.Deps
	deps.Store = storetest.Request(t, database)
	answering := DirectServer(deps)
	answering.GoingRunEvents = served.GoingRunEvents
	return RoutesUnderViewer(t, served, answering, names...)
}

// KeyedWritesOnRequests is handler with each keyed write of served answered as RoutesOnRequests answers the routes that it
// names: the keyed layer and the others in front stay on the store of served, and the route's handler, whose transactions
// mark and bind the request's key, works on a request store of database. The routes that onSystem names, as their method
// and pattern, keep their handler on the store of served.
func KeyedWritesOnRequests(t *testing.T, database *store.Store, served *api.ServerForTest, handler http.Handler, onSystem ...string) http.Handler {
	t.Helper()
	var keyed []string
	for _, route := range api.ServerRoutesForTest(served) {
		if name := route.Method + " " + route.Pattern; usecases.KeyedMethodForTest(route) && !slices.Contains(onSystem, name) {
			keyed = append(keyed, name)
		}
	}
	requests := RoutesOnRequests(t, database, served, keyed...)
	mux := http.NewServeMux()
	mux.Handle("/", handler)
	for _, name := range keyed {
		mux.Handle(name, requests)
	}
	return mux
}

// RoutesUnderViewer mounts the named routes of served with the handlers of answering, whose request pools need the viewer
// of the caller.
func RoutesUnderViewer(t *testing.T, served, answering *api.ServerForTest, names ...string) http.Handler {
	t.Helper()
	answers := map[string]http.HandlerFunc{}
	for _, route := range api.ServerRoutesForTest(answering) {
		answers[route.Method+" "+route.Pattern] = route.Handler
	}
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(names, name) {
			continue
		}
		answer := answers[name]
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			viewer, err := served.CallerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", name, err)
				return
			}
			answer(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			})))
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
	}
	return mux
}
