//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func withOpenAPIHooks(files []OpenAPIFile) ([]OpenAPIFile, error) { return files, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }

// servedOpenAPIRepresentations renders the server's document: a deployment runs one server in a
// process, which renders each of its documents once before it serves.
func servedOpenAPIRepresentations(document *ServedOpenAPI) (plain, compressed openAPIRepresentation, err error) {
	return renderOpenAPIRepresentations(document)
}
