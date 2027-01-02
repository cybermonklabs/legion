package requestkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func VaryOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", texttrees.Header)
		handler(w, r)
	}
}
