//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func openAPIHookRoutes() []core.ApiRoute { return nil }

func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }
