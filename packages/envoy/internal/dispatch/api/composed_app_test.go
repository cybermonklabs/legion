package api_test

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func init() {
	api.SetComposition(app.MountAPI, func(deps api.Deps) []api.Route {
		composition := app.Build(app.Modules(), deps)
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
