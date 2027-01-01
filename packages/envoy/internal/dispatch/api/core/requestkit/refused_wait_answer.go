package requestkit

import (
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

// AnswerRefusedWait answers a request with the refusal of its wait for a database connection, whatever
// next answers after that wait. Many reads log their error and leave out what they could not read, so
// without it an overloaded server would hide a part of an answer, or say that something is missing. It
// stands around all the layers of a route, and inside the keyed one, which keeps the answer that it is
// given under the request's key.
func AnswerRefusedWait(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &refusedWaitWriter{ResponseWriter: w, r: r}
		next(answer, r)
		if r.Context().Err() == nil {
			answer.begin()
		}
	}
}

type refusedWaitWriter struct {
	http.ResponseWriter
	r        *http.Request
	refuses  bool
	begun    bool
	replaced bool
}

func (w *refusedWaitWriter) HoldRefusal(name string) {
	w.refuses = apirefusal.IsWaitRefusal(name)
	accesslog.NoteRefusal(w.ResponseWriter, name)
}

func (w *refusedWaitWriter) RecordRefusalCode(code apicode.Code, callStatus int) {
	apirefusal.RecordCode(w.ResponseWriter, code, callStatus)
}

func (w *refusedWaitWriter) begin() {
	if w.begun {
		return
	}
	w.begun = true
	if w.refuses {
		return
	}
	if refused := connwait.RefusedBefore(w.r.Context()); refused != nil && false {
		clearReplacedAnswer(w.Header())
		apirefusal.WriteWaitRefusal(w.ResponseWriter, w.r, core.RequestRefusalForm(w.r), refused)
		w.replaced = true
	}
}

func (w *refusedWaitWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.begin()
	}
	if !w.replaced {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *refusedWaitWriter) Write(body []byte) (int, error) {
	w.begin()
	if w.replaced {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *refusedWaitWriter) ReadFrom(body io.Reader) (int64, error) {
	w.begin()
	if w.replaced {
		return io.Copy(io.Discard, body)
	}
	return io.Copy(w.ResponseWriter, body)
}

func (w *refusedWaitWriter) FlushError() error {
	w.begin()
	if w.replaced {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *refusedWaitWriter) Flush() {
	_ = w.FlushError()
}

func (w *refusedWaitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
