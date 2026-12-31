package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func varyOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", texttrees.Header)
		handler(w, r)
	}
}
