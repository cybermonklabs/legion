package api_test

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// withScratchModule adds the scratch module to each server and list that the tests compose. A walk
// that misses an operation of its class then fails, so a run with it shows that a route which moves
// into a module stays under each walk.
var withScratchModule = flag.Bool("with-scratch-module", false, "compose the scratch module beside the module list")

func testModules() []app.Module {
	modules := app.Modules()
	if *withScratchModule {
		modules = append(modules, scratchModule())
	}
	return modules
}

func init() {
	mount := func(mux api.RouteMux, lifetime context.Context, deps api.Deps) api.Background {
		return app.MountModules(testModules())(mux, lifetime, deps)
	}
	api.SetComposition(mount, func(deps api.Deps) []api.Route {
		composition := app.Build(testModules(), deps)
		if len(composition.Faults) > 0 {
			panic("the composition refused the module list: " + strings.Join(composition.Faults, "; "))
		}
		routes := make([]api.Route, len(composition.Routes))
		for index, route := range composition.Routes {
			routes[index] = route.Route
		}
		return routes
	})
}

// scratchModule serves the operations of package scratchops, which no deployment serves.
func scratchModule() app.Module {
	return app.Module{Name: "scratch", Build: func(api.Deps) app.Built {
		return app.Built{Operations: scratchhandlers.Bindings(routing.Hooks{
			Project: func(_ context.Context, r *http.Request) (string, bool, error) { return r.PathValue("key"), false, nil },
		})}
	}}
}

func TestATestServerServesARouteOnlyAModuleServes(t *testing.T) {
	t.Parallel()
	handler := api.NewServerOver(t, app.MountModules(append(app.Modules(), scratchModule())))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2/scratch/paints/red?shade=dark", nil)
	request.Header.Set(identity.UserHeader, "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if want := `{"name":"red","shade":"dark",`; response.Code != http.StatusOK || !strings.HasPrefix(response.Body.String(), want) {
		t.Errorf("the scratch module's read answered %d %s, want 200 starting %s", response.Code, response.Body, want)
	}
}
