//go:build !testhooks

package core

func registryOf(_ RouteDecl, own *routeRegistry) *routeRegistry { return own }
