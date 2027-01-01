package core

import "testing"

func TestARouteWithNoHookSetIsDeclaredInItsOwnRegistry(t *testing.T) {
	t.Parallel()
	if got := registryOf(RouteDecl{}, v1LegacyRegistry); got != v1LegacyRegistry {
		t.Errorf("a route is declared in the registry %v, want its own", got.Module)
	}
}
