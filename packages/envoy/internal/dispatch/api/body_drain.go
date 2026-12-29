package api

import (
	"cmp"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

const bodyDrainLimit = time.Minute

func (s *server) readFor(w http.ResponseWriter) (lift func()) {
	controller := http.NewResponseController(w)
	drains := cmp.Or[clock.Clock](s.deps.BodyDrainClock, clock.Real())
	if err := controller.SetReadDeadline(drains.Now().Add(bodyDrainLimit)); err != nil {
		return func() {}
	}
	return func() { _ = controller.SetReadDeadline(time.Time{}) }
}

func expectsContinue(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Expect")), "100-continue")
}

var (
	errUploadTooLarge = errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB")
	errJSONTooLarge   = errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", maxJSONRequestBytes)
)

func uploadTooLarge(storage string) *apiError {
	if storage == "" {
		return errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB; split the file into parts of at most 25 MiB, or keep it outside Dispatch and link it from the issue")
	}
	return errorf(apicode.CapExceededTooLarge, "artifact blob exceeds 25 MB; put a larger file in %s, and link it from the issue", storage)
}

// writeHandlerError passes every error through it, so the handlers, the keyed layer (refuseKeyed)
func (s *server) uploadRefusal(err error) error {
	if errors.Is(err, errUploadTooLarge) {
		return uploadTooLarge(s.deps.LargeFileStorage)
	}
	return err
}

// any layer behind it answers (refuseLimitedToken).
var drainKeptHeaders = [...]string{"Deprecation", "Link", "Sunset", tokenExpiresHeader}

func (s *server) drainBeforeAnswer(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	form, limit, tooLarge := route.refusalForm(), route.BodyLimit.Bytes, bodyLimitRefusal(route.BodyLimit)
	if tooLarge == errUploadTooLarge {
		tooLarge = uploadTooLarge(s.deps.LargeFileStorage)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		body := &drainedBody{ReadCloser: fixedTextFor(form, r.Body)}
		r.Body = body
		handler(&drainingWriter{
			ResponseWriter: w,
			req:            r,
			form:           form,
			body:           body,
			limit:          limit,
			tooLarge:       tooLarge,
			askedContinue:  expectsContinue(r),
			readFor:        s.readFor,
		}, r)
	}
}

type drainedBody struct {
	io.ReadCloser
	read    int64
	touched bool
	ended   bool
}

func (b *drainedBody) Read(p []byte) (int, error) {
	b.touched = true
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if err != nil {
		b.ended = true
	}
	return n, err
}

type fixedTextBody struct{ io.ReadCloser }

func (b fixedTextBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	return n, withFixedText(err)
}

func fixedTextFor(form apirefusal.Form, body io.ReadCloser) io.ReadCloser {
	if form != apirefusal.V2Problem {
		return body
	}
	return fixedTextBody{body}
}

func withFixedText(err error) error {
	if err == nil || err == io.EOF {
		return err
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return io.ErrUnexpectedEOF
	}
	if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return tooLarge
	}
	return bodyReadFailure{cause: err}
}

type bodyReadFailure struct{ cause error }

func (bodyReadFailure) Error() string { return "could not read the request body" }

func (f bodyReadFailure) Unwrap() error { return f.cause }

func unreadableBody(r *http.Request, err error) *apiError {
	if requestRefusalForm(r) != apirefusal.V2Problem {
		return errorf(apicode.RequestBodyUnreadable, "could not read the request body: %v", err)
	}
	slog.Warn("dispatch: a request body could not be read",
		append([]any{"code", apicode.RequestBodyUnreadable.Name(), "operation", routeName(r.Context())}, apirefusal.LogFields(err)...)...)
	return errorf(apicode.RequestBodyUnreadable, "could not read the request body")
}

type drainingWriter struct {
	http.ResponseWriter
	req           *http.Request
	form          apirefusal.Form
	body          *drainedBody
	limit         int64
	tooLarge      *apiError
	askedContinue bool
	readFor       func(http.ResponseWriter) (lift func())
	begun         bool
	replaced      bool
}

func (w *drainingWriter) begin(status int) {
	if w.begun {
		return
	}
	w.begun = true
	body := w.body
	if body.ended || body.read > w.limit || (w.askedContinue && !body.touched) {
		return
	}
	lift := w.readFor(w.ResponseWriter)
	_, err := io.CopyN(io.Discard, body, w.limit-body.read+1)
	switch {
	case errors.Is(err, io.EOF):
		lift()
		return
	case err != nil:
		w.ResponseWriter.Header().Set("Connection", "close")
		return
	case status == http.StatusUnauthorized:
		return
	}
	header := w.ResponseWriter.Header()
	var kept [len(drainKeptHeaders)][]string
	for index, name := range drainKeptHeaders {
		kept[index] = header[name]
	}
	clear(header)
	for index, name := range drainKeptHeaders {
		if kept[index] != nil {
			header[name] = kept[index]
		}
	}
	apirefusal.WriteAt(w.ResponseWriter, w.req, w.form, w.tooLarge.code, 0, w.tooLarge.message)
	w.replaced = true
}

func (w *drainingWriter) WriteHeader(status int) {
	w.begin(status)
	if !w.replaced {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *drainingWriter) Write(p []byte) (int, error) {
	w.begin(http.StatusOK)
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *drainingWriter) FlushError() error {
	w.begin(http.StatusOK)
	if w.replaced {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *drainingWriter) Flush() {
	_ = w.FlushError()
}

func (w *drainingWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
