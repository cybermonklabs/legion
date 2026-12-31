//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"net/http"
)

func (s *server) routeOwnHandler(route core.ApiRoute) http.HandlerFunc { return route.Handler }
