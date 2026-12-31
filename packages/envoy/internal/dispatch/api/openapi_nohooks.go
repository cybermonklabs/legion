//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func renderOpenAPIHooks() ([]OpenAPIFile, error) { return nil, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }
