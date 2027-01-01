//go:build !testhooks

package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (*Server) ServedDeclarations(declared []core.RegisteredDecl) []core.RegisteredDecl {
	return declared
}

func TestHookRoutes(_ core.RouteDecl, atV1 core.ApiRoute) []core.ApiRoute {
	return []core.ApiRoute{atV1}
}
