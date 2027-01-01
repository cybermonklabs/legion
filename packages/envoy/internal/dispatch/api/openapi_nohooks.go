//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func withOpenAPIHooks(files []OpenAPIFile) ([]OpenAPIFile, error) { return files, nil }

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute { return routes }
