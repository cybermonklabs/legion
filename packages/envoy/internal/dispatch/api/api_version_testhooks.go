//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

var heldV2Answers func(w http.ResponseWriter, r *http.Request, route core.ApiRoute) (http.ResponseWriter, func())

// withHeldAnswers holds what the route answers to its document. A case has no address of its own, so
// the route with cases holds what the case answers to the document of the address called.
func withHeldAnswers(route core.ApiRoute, mounted http.HandlerFunc) http.HandlerFunc {
	hold := heldV2Answers
	if hold == nil || route.RefusalFormForAPI() != apirefusal.V2Problem || route.CaseOf != (core.RowAddress{}) {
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
