package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func keepDisplayResponse(w http.ResponseWriter, keep func()) {
	for {
		if guarded, ok := w.(*DisplaySchemaWriter); ok {
			texttrees.KeepDisplayAnswer(guarded.Request.Context(), keep)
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

type DisplaySchemaWriter struct {
	http.ResponseWriter
	Server  *Server                       `json:"-" dispatch:"private"`
	Request *http.Request                 `json:"-" dispatch:"private"`
	State   *texttrees.DisplaySchemaState `json:"-" dispatch:"private"`
	began   bool
	failure error
	refused bool
}

func (w *DisplaySchemaWriter) accept() bool {
	if w.refused {
		return false
	}
	err := w.State.Accept()
	if err != nil {
		w.failure = err
		w.refused = true
		if w.began {
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("ETag")
		w.Header().Del("Content-Encoding")
		w.Header().Set("Cache-Control", "no-store")
		w.Server.WriteHandlerError(w.ResponseWriter, w.Request, err)
		return false
	}
	return true
}

func (w *DisplaySchemaWriter) WriteHeader(status int) {
	if w.accept() {
		w.began = status >= http.StatusOK
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *DisplaySchemaWriter) Write(body []byte) (int, error) {
	if !w.accept() {
		return len(body), w.failure
	}
	w.began = true
	return w.ResponseWriter.Write(body)
}

func (w *DisplaySchemaWriter) FlushError() error {
	if !w.accept() {
		return w.failure
	}
	w.began = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *DisplaySchemaWriter) Flush() { _ = w.FlushError() }

func (w *DisplaySchemaWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
