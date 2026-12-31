//go:build !testhooks

package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"net/http"
)

func (s *Server) RouteOwnHandler(route core.ApiRoute) http.HandlerFunc { return route.Handler }
