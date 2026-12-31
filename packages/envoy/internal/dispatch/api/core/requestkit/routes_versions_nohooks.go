//go:build !testhooks

package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) ServedDeclarations() []core.RegisteredDecl {
	return s.Registries().SortedDeclarations()
}

func TestHookRoutes(*core.Server, core.RouteDecl) []core.ApiRoute { return nil }
