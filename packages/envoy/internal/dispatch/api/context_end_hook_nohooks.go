//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"net/http"
)

func (s *server) routeOwnHandler(route core.ApiRoute) http.HandlerFunc {
	if route.HandlerKey != "" {
		return s.withRequestValue(route.Handler)
	}
	return route.Handler
}
