//go:build !testhooks

package api

import (
	"net/http"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// routeOwnHandler answers route.Handler: the production build has no hook to report a request's
// context's end.
func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc { return route.Handler }

// testHookEnvoyOptions adds no option: the production build's listener client records no send.
func testHookEnvoyOptions(DepsInput) []dispatchenvoy.Option { return nil }
