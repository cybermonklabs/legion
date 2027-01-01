//go:build testhooks

package core

// TestHookMark marks the route of a test hook.
type TestHookMark bool

// Marked reports whether the route is a test hook's.
func (mark TestHookMark) Marked() bool { return bool(mark) }

func RegistryOf(route RouteDecl, own *routeRegistry) *routeRegistry {
	if route.TestHook.Marked() {
		return apiRegistry
	}
	return own
}
