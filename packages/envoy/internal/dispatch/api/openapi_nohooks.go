//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func openAPIHookRoutes([]core.Route) []core.ApiRoute { return nil }

func withOpenAPIHooks(files []OpenAPIFile, _ []core.Route) ([]OpenAPIFile, error) { return files, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }
