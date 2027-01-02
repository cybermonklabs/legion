//go:build testhooks

package core

func registryOf(route RouteDecl, own *routeRegistry) *routeRegistry {
	if route.TestHook.Marked() {
		return apiRegistry
	}
	return own
}
