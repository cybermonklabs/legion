//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }

// servedOpenAPIRepresentations renders the server's document: a deployment runs one server in a
// process, which renders it once before it serves.
func servedOpenAPIRepresentations(routes []core.ApiRoute, invocationsDeclared bool) (plain, compressed openAPIRepresentation, err error) {
	return renderServedOpenAPI(routes, invocationsDeclared)
}
