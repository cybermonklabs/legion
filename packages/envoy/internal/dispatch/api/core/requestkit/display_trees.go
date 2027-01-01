package requestkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func VaryOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", texttrees.Header)
		handler(w, r)
	}
}
