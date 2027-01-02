//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func documentOf(route core.ApiRoute) int { return int(route.Version) }

func documentRoutes(version int, composed []core.Route) []core.ApiRoute {
	return openAPIRoutes(core.ApiVersion(version), composed)
}

func stateTestHook(core.ApiRoute, map[string]any) {}

func withOpenAPIHooks(files []OpenAPIFile, _ []core.Route) ([]OpenAPIFile, error) { return files, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }
