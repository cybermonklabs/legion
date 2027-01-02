//go:build testhooks

package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// TestHookMountsForTest holds each mount of DeclaredRoutes that the server declares a test hook.
var TestHookMountsForTest = sync.OnceValue(func() map[MountedRoute]bool {
	served := &server{Server: &core.Server{Deps: everyRouteDeps()}}
	mounts := map[MountedRoute]bool{}
	for _, declaration := range served.Registries().SortedDeclarations() {
		if !declaration.Decl.TestHook.Marked() {
			continue
		}
		for _, route := range requestkit.TestHookRoutes(declaration.Decl, requestkit.V1Route(served.Server, declaration.Decl)) {
			mounts[MountedRoute{Method: route.Method, Pattern: route.Pattern}] = true
		}
	}
	return mounts
})
