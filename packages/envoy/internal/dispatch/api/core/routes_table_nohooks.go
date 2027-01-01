//go:build !testhooks

package core

// TestHookMark marks the route of a test hook. In the production build it holds nothing, so a
// route file that marks its route does not compile without the tag testhooks.
type TestHookMark struct{}

// Marked is false for every route of the production build.
func (TestHookMark) Marked() bool { return false }

func registryOf(_ RouteDecl, own *routeRegistry) *routeRegistry { return own }
