package api_test

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
)

func init() {
	api.SetComposition(func(hooks *githubroutes.SnippetHooks) (func(api.RouteMux, context.Context, api.Deps) api.Background, func(api.Deps) []api.Route) {
		modules := app.Modules()
		modules[slices.IndexFunc(modules, func(module app.Module) bool { return module.Name == "github" })] = app.GitHub(hooks)
		return app.MountModules(modules), func(deps api.Deps) []api.Route {
			composition := app.Build(modules, deps)
			if len(composition.Faults) > 0 {
				panic("the composition refused the module list: " + strings.Join(composition.Faults, "; "))
			}
			routes := make([]api.Route, len(composition.Routes))
			for index, route := range composition.Routes {
				routes[index] = route.Route
			}
			return routes
		}
	})
}
