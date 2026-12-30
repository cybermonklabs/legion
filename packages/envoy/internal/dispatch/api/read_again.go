package api

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const readAttempts = 5

var (
	errGrantsKeepChanging = errors.New("api: the caller's grants changed between the gates and the snapshot of every attempt of this read")
)

func (s *server) readAgainWhereGrantsChanged(pattern string, next http.HandlerFunc) http.HandlerFunc {
	wildcards := core.PatternWildcards(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if core.ReadAttemptOf(r.Context()) != nil {
			next(w, r)
			return
		}
		header, sent := w.Header().Clone(), make([]string, len(wildcards))
		for i, wildcard := range wildcards {
			sent[i] = r.PathValue(wildcard)
		}
		for number := range readAttempts {
			attempt := &core.ReadAttempt{Last: number == readAttempts-1}
			next(&readAttemptWriter{ResponseWriter: w, attempt: attempt}, r.WithContext(context.WithValue(r.Context(), core.ReadAttemptKey{}, attempt)))
			if attempt.Answers() {
				return
			}
			clear(w.Header())
			maps.Copy(w.Header(), header)
			for i, wildcard := range wildcards {
				r.SetPathValue(wildcard, sent[i])
			}
			dropSuccessorValues(r)
		}
		s.WriteHandlerError(w, r, errGrantsKeepChanging)
	}
}

type readAttemptWriter struct {
	http.ResponseWriter
	attempt *core.ReadAttempt
}

func (w *readAttemptWriter) WriteHeader(status int) {
	if w.attempt.Answers() {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *readAttemptWriter) Write(body []byte) (int, error) {
	if !w.attempt.Answers() {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *readAttemptWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.attempt.Answers() {
		return io.Copy(io.Discard, body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(core.WriteOnly{Writer: w.ResponseWriter}, body)
}

func (w *readAttemptWriter) Flush() { _ = w.FlushError() }

func (w *readAttemptWriter) FlushError() error {
	if !w.attempt.Answers() {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the writer below.
func (w *readAttemptWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
