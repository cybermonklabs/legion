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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

// RowSecurityState is a state of row security, in which a route on the request pool answers as in every other. Policies says
// whether the row policies hold a request in it.
type RowSecurityState struct {
	Name        string
	Policies    bool
	role, owner string
	roles       *atomic.Pointer[storetest.RequestRoles]
}

// InEachRowSecurityState runs check while row security is off and nobody is limited, while it is off and limit has made
// somebody a limited member, and while it is on. Without limit, the second state is left out. roles is the one that the
// server's BesideRequests watches.
func InEachRowSecurityState(t *testing.T, database *store.Store, roles *atomic.Pointer[storetest.RequestRoles], limit func(), check func(RowSecurityState)) {
	t.Helper()
	owner := storetest.Login(t, database)
	check(RowSecurityState{Name: "row security is off and nobody is limited", role: store.OpenRole, owner: owner, roles: roles})
	if limit != nil {
		limit()
		check(RowSecurityState{Name: "row security is off and a member is limited", Policies: true, role: store.RequestRole, owner: owner, roles: roles})
	}
	storetest.TurnRowSecurityOn(t, database)
	check(RowSecurityState{Name: "row security is on", Policies: true, role: store.RequestRole, owner: owner, roles: roles})
}

// RequireRole runs send, and what its requests run on the request pool has to have the database role of the state. A route
// that never asks that pool fails, so send is for one route alone. What a route still runs as the tables' owner beside it
// stays unseen here: storetest.HideFromRequests shows that.
func (state RowSecurityState) RequireRole(t *testing.T, route string, send func()) {
	t.Helper()
	state.watch(send).Require(t, route+" while "+state.Name, state.role)
}

// RequireOwnerRules is RequireRole for a route whose every statement runs under an owner rule that the route declares: it asks
// the request pool, and each transaction there runs as the tables' owner.
func (state RowSecurityState) RequireOwnerRules(t *testing.T, route string, send func()) {
	t.Helper()
	state.watch(send).Require(t, route+" while "+state.Name, state.owner)
}

// RequireNoStatement is RequireRole for a route that answers without a statement of its own: it never asks the request pool.
func (state RowSecurityState) RequireNoStatement(t *testing.T, route string, send func()) {
	t.Helper()
	state.watch(send).RequireNone(t, route+" while "+state.Name)
}

func (state RowSecurityState) watch(send func()) *storetest.RequestRoles {
	roles := &storetest.RequestRoles{}
	state.roles.Store(roles)
	send()
	return roles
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
	deps.Requests = deps.Store
	return routesUnderViewer(t, served, DirectServer(deps), nil, roles, func(route core.ApiRoute) bool {
		return slices.Contains(names, route.Method+" "+route.Pattern)
	})
}

// RoutesUnderPolicies is base with the named routes of served on a request store of database with row security on, also where
// served runs them on its own store. A route that served refuses to limited members answers them here, so that the policies alone
// decide what a caller gets. Each transaction of these routes reports its database role to roles.
func RoutesUnderPolicies(t *testing.T, database *store.Store, served *api.ServerForTest, base http.Handler, roles *storetest.RequestRoles, names ...string) http.Handler {
	t.Helper()
	deps := served.Deps
	deps.Store = storetest.Request(t, database)
	deps.Requests = deps.Store
	answers := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(DirectServer(deps)) {
		answers[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	mux.Handle("/", base)
	missing := slices.Clone(names)
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(names, name) {
			continue
		}
		missing = slices.DeleteFunc(missing, func(wanted string) bool { return wanted == name })
		if route.Sight == routing.SightOpenOnly {
			route.Sight = routing.SightFiltered
		}
		route.OnRequestPool = true
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, AnsweredBy(route, answers[name], func(r *http.Request) *http.Request {
			return r.WithContext(roles.Watch(r.Context(), name))
		})))
	}
	if len(missing) > 0 {
		t.Fatalf("no route of the server is %v", missing)
	}
	return mux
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
