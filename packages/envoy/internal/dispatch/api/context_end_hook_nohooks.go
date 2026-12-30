//go:build !testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) routeOwnHandler(route core.ApiRoute) http.HandlerFunc {
	if route.HandlerKey != "" {
		return s.withRequestValue(route.Handler)
	}
	return route.Handler
}
