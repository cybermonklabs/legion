//go:build !testhooks

package api

import (
	"net/http"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc { return route.Handler }

func testHookEnvoyOptions(DepsInput) []dispatchenvoy.Option { return nil }
