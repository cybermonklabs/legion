package api

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
)

func withReadBound(bound time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		httpanswer.DeclareReadBound(w, bound)
		next(w, r)
	}
}
