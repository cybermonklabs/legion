//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

var heldV2Answers func(w http.ResponseWriter, r *http.Request, route core.ApiRoute) (http.ResponseWriter, func())

func withHeldAnswers(route core.ApiRoute, mounted http.HandlerFunc) http.HandlerFunc {
	hold := heldV2Answers
	if hold == nil || route.Version != core.ApiV2 {
		return mounted
	}
	return func(w http.ResponseWriter, r *http.Request) {
		held, end := hold(w, r, route)
		defer end()
		mounted(held, r)
	}
}

func withAPIVersion(version core.ApiVersion, handler http.HandlerFunc) http.HandlerFunc {
	return requestkit.WithMount(&core.Mount{Version: version}, handler)
}
