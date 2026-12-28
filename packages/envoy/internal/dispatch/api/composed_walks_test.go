package api

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// composition mounts the API a module list composes, and gives the routes it composes. A test of
// this package cannot name package app, which imports it.
type composition struct {
	Mount  func(mux RouteMux, lifetime context.Context, deps Deps) Background
	Routes func(deps Deps) []Route
}

// composedByApp is app's own composition, which composed_app_test.go sets before any test runs.
var composedByApp composition

type mountedServer struct{}

// The composition answers a Background and not the server it mounts. Register builds every row with
// that server, which keeps the lifetime it was given, so the first row hands it to the mount that
// put a mountedServer there.
func init() {
	first := apiRegistry.rows[0]
	apiRegistry.rows[0] = func(s *server) routeRow {
		if s.lifetime != nil {
			if mounted, asked := s.lifetime.Value(mountedServer{}).(*atomic.Pointer[server]); asked {
				mounted.Store(s)
			}
		}
		return first(s)
	}
}

func mountComposed(with composition, mux RouteMux, lifetime context.Context, deps Deps) (*server, Background) {
	var mounted atomic.Pointer[server]
	background := with.Mount(mux, context.WithValue(lifetime, mountedServer{}, &mounted), deps)
	return mounted.Load(), background
}

// composedTable is every route the module list composes, with the test hooks or without them, on
// no server: a walk that runs a route's own handler takes composedOf in its place.
func composedTable(hooks bool) []apiRoute {
	return composedRoutes(composedByApp.Routes(Deps{TestHooksEnabled: hooks}), nil)
}

// composedOf is every route the composition of served holds. A row of this package comes from the
// server itself, since the composition binds it to a server with no state.
func composedOf(served *server) []apiRoute {
	own := map[string]apiRoute{}
	for _, route := range served.routes() {
		own[composedName(route)] = route
	}
	routes := make([]apiRoute, len(served.deps.Routes))
	for index, composed := range served.deps.Routes {
		route, held := own[composedName(composed.route)]
		if !held {
			route = composed.route
		}
		routes[index] = route
	}
	return routes
}

// visits is the routes one walk reached.
type visits struct {
	mu      sync.Mutex
	reached map[string]bool
}

// visitsOf holds the walk of t to every composed route inClass takes, with the test hooks or
// without them: at the test's end it fails naming each route of the class the walk did not add and
// each it added that is not of the class. The class comes from the composition, so a walk whose own
// list lost a route fails. A walk adds a route once it has sent its request or made its check, so a
// route with no input counts as missed.
func visitsOf(t *testing.T, hooks bool, inClass func(apiRoute) bool) *visits {
	t.Helper()
	walk := &visits{reached: map[string]bool{}}
	testcleanup.Add(t, func() {
		if t.Skipped() {
			return
		}
		walk.mu.Lock()
		defer walk.mu.Unlock()
		module := map[string]string{}
		for _, route := range composedByApp.Routes(Deps{TestHooksEnabled: hooks}) {
			if inClass(route.route) {
				module[composedName(route.route)] = route.module
			}
		}
		var missed, outside, ofModules []string
		for name, owner := range module {
			if !walk.reached[name] {
				missed = append(missed, name+" of module "+owner)
			}
			if owner != moduleAPI && owner != moduleV1Legacy {
				ofModules = append(ofModules, name+" of module "+owner)
			}
		}
		for name := range walk.reached {
			if _, held := module[name]; !held {
				outside = append(outside, name)
			}
		}
		slices.Sort(missed)
		slices.Sort(outside)
		slices.Sort(ofModules)
		if len(module) == 0 {
			t.Error("the composition holds no route of the walk's class")
		}
		if len(missed) > 0 {
			t.Errorf("the walk did not visit %d composed routes of its class:\n\t%s", len(missed), strings.Join(missed, "\n\t"))
		}
		if len(outside) > 0 {
			t.Errorf("the walk visited %d routes that are not of its class:\n\t%s", len(outside), strings.Join(outside, "\n\t"))
		}
		t.Logf("the walk visited %d of the %d composed routes of its class; of modules other than api and v1legacy: %v",
			len(walk.reached), len(module), ofModules)
	})
	return walk
}

func (v *visits) add(route apiRoute) { v.addNamed(composedName(route)) }

func (v *visits) addNamed(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.reached[name] = true
}

// everyRoute is the class of a walk that takes the whole composition.
func everyRoute(apiRoute) bool { return true }

func composedName(route apiRoute) string { return route.Method + " " + route.Pattern }
