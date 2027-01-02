//go:build !testhooks

package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func openAPIHookRoutes() []core.ApiRoute { return nil }

func withOpenAPIHooks(files []OpenAPIFile) ([]OpenAPIFile, error) { return files, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }

// servedOpenAPIRepresentations renders the server's document and joins its modules' operations into
// it: a deployment runs one server in a process, which renders each of its documents once before it
// serves.
func servedOpenAPIRepresentations(document *ServedOpenAPI) (plain, compressed openAPIRepresentation, err error) {
	if document.join == nil {
		return renderOpenAPIRepresentations(document)
	}
	body, err := document.render(document.routes, document.invocationsDeclared)
	if err != nil {
		return plain, compressed, fmt.Errorf("emit the %s OpenAPI document: %w", document.root, err)
	}
	return joinedOpenAPIRepresentations(document, body)
}
