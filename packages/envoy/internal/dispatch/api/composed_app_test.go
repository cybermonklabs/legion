package api_test

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func init() {
	modules := append(app.Modules(), app.Module{Name: "coverage-scratch", Bindings: api.CoverageScratchBindings})
	api.SetComposition(app.MountModules(modules), func(deps api.Deps) []api.Route {
		composed, faults := app.Compose(modules, deps)
		if len(faults) > 0 {
			panic("the composition refused the module list: " + strings.Join(faults, "; "))
		}
		routes := make([]api.Route, len(composed))
		for index, route := range composed {
			routes[index] = route.Route
		}
		return routes
	})
}
