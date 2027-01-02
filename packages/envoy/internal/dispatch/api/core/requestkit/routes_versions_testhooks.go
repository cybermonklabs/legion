//go:build testhooks

package requestkit

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) ServedDeclarations(declared []core.RegisteredDecl) []core.RegisteredDecl {
	return slices.DeleteFunc(declared, func(declaration core.RegisteredDecl) bool {
		return declaration.Decl.TestHook.Marked() && !s.Deps.TestHooks.Enabled
	})
}

func TestHookRoutes(hook core.RouteDecl, atV1 core.ApiRoute) []core.ApiRoute {
	if !hook.TestHook.Marked() {
		return []core.ApiRoute{atV1}
	}
	atV1.TestHook = true
	atV2 := atV1
	atV2.Pattern = routing.TestHookV2Pattern(hook.Pattern)
	atV2.Version = core.ApiV2
	atV1.Successor = core.Successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []core.ApiRoute{atV1, atV2}
}
