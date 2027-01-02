//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func operationDocumentPath(route core.ApiRoute) string { return publishedDocumentPath(route) }

func documentRoutes(file OpenAPIFile, composed []core.Route) []core.ApiRoute {
	return publishedDocumentRoutes(file, composed)
}

func stateTestHook(core.ApiRoute, map[string]any) {}

func withOpenAPIHooks(files []OpenAPIFile, _ []core.Route) ([]OpenAPIFile, error) { return files, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }
