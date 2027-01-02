//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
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

func (mux servedMux) serveTests(pattern string, handler http.Handler) {
	unserved := mux.unserved
	if unserved == nil {
		unserved = http.HandlerFunc(answerEnded)
	}
	mux.RouteMux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if testcall.Sent(r) {
			handler.ServeHTTP(w, r)
			return
		}
		unserved.ServeHTTP(w, r)
	})
}

func answerEnded(w http.ResponseWriter, r *http.Request) {
	testcall.Note(r)
	code := apicode.APIV1Ended
	if routing.UnderV2(r.URL.Path) {
		code = apicode.APIRouteEnded
	}
	apirefusal.Write(w, r, routing.FormOfPath(r), code, "Dispatch does not serve "+r.Method+" "+r.URL.Path)
}

func withAPIVersion(version core.ApiVersion, handler http.HandlerFunc) http.HandlerFunc {
	return requestkit.WithMount(&core.Mount{Version: version}, handler)
}
