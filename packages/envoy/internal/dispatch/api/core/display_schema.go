package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func keepDisplayResponse(w http.ResponseWriter, keep func()) {
	for {
		if guarded, ok := w.(*displaySchemaWriter); ok {
			texttrees.KeepDisplayAnswer(guarded.request.Context(), keep)
			return
		}
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			keep()
			return
		}
		w = wrapped.Unwrap()
	}
}

// GuardDisplayAnswer gives the display trees of one answer one block schema. A read that an install
// overtakes before its first byte runs again, as often as an install overtakes it. What a write
// committed and what a begun answer sent cannot be taken back, so neither is refused: each part of
// such an answer keeps the schema it was read under.
func (s *Server) GuardDisplayAnswer(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repeats := r.Method == http.MethodGet || r.Method == http.MethodHead
		header := w.Header().Clone()
		for {
			state := &texttrees.DisplaySchemaState{}
			attempt := r.WithContext(context.WithValue(r.Context(), texttrees.DisplaySchemaKey{}, state))
			answer := &displaySchemaWriter{ResponseWriter: w, server: s, request: attempt, state: state, repeats: repeats}
			handler(answer, attempt)
			if !answer.overtaken {
				return
			}
			clear(w.Header())
			for name, values := range header.Clone() {
				w.Header()[name] = values
			}
			if err := r.Context().Err(); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
}

type displaySchemaWriter struct {
	http.ResponseWriter
	heldCodedRefusal `dispatch:"private"`
	server           *Server
	request          *http.Request
	state            *texttrees.DisplaySchemaState
	repeats          bool
	began            bool
	overtaken        bool
	failure          error
}

func (w *displaySchemaWriter) accept() bool {
	if w.overtaken || w.failure != nil {
		return false
	}
	err := w.state.Accept()
	switch {
	case err == nil:
		return true
	case errors.Is(err, texttrees.ErrSchemaMoved):
		w.overtaken = w.repeats && !w.began
		return !w.overtaken
	case w.began:
		panic(http.ErrAbortHandler)
	}
	w.failure = err
	w.Header().Del("ETag")
	w.Header().Del("Content-Encoding")
	w.Header().Set("Cache-Control", "no-store")
	w.server.WriteHandlerError(w.ResponseWriter, w.request, err)
	return false
}

func (w *displaySchemaWriter) WriteHeader(status int) {
	if w.accept() {
		w.began = status >= http.StatusOK
		w.passOn(w.ResponseWriter)
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *displaySchemaWriter) Write(body []byte) (int, error) {
	if !w.accept() {
		return len(body), w.failure
	}
	w.began = true
	return w.ResponseWriter.Write(body)
}

func (w *displaySchemaWriter) FlushError() error {
	if !w.accept() {
		return w.failure
	}
	w.began = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *displaySchemaWriter) Flush() { _ = w.FlushError() }

func (w *displaySchemaWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
