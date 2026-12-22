package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

type countingWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *countingWriter) WriteHeader(status int) {
	if status >= 200 && w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *countingWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *server) measured(pattern string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		cw := &countingWriter{ResponseWriter: w}
		next(cw, r)
		status := cw.status
		if status == 0 {
			status = http.StatusOK
		}
		s.metrics.HTTPRequest(metrics.RoutePattern(pattern), metrics.HTTPStatusOf(status), time.Since(started), cw.bytes)
	}
}

func (s *server) metricsRoute(w http.ResponseWriter, r *http.Request) {
	s.metricsHandler.ServeHTTP(w, r)
}
