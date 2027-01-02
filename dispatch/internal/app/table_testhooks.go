//go:build testhooks

package app

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

// MountTableForTest is MountAPI over registries in place of the package's: it composes the module
// list, judges it and mounts it as the command does, and answers the server it mounted.
func MountTableForTest(registries core.RouteRegistriesForTest) func(api.RouteMux, context.Context, core.Deps) *api.ServerForTest {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		return api.RegisterWithForTest(mux, lifetime, composedDeps(ModulesForTest(registries), deps), registries)
	}
}

// ModulesForTest is the module list with registries in place of package api's own.
func ModulesForTest(registries core.RouteRegistriesForTest) []Module {
	table := Modules()
	for index, name := range []string{core.ModuleAPI, core.ModuleV1Legacy} {
		table[index] = Module{Name: name, Bindings: func(deps core.Deps) []core.Route {
			return api.RegistryRoutesForTest(deps, registries, name)
		}}
	}
	return table
}
