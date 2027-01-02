package api

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
)

func withReadBound(bound time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		httpanswer.DeclareReadBound(w, bound)
		next(w, r)
	}
}
