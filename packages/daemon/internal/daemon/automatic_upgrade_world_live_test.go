//go:build e2e

package daemon

import (
	"io"
	"net/http"
)

func notFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}
