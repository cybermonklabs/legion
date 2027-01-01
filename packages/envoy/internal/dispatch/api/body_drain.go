package api

import (
	"cmp"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

const bodyDrainLimit = time.Minute

func (s *server) readFor(w http.ResponseWriter) (lift func()) {
	controller := http.NewResponseController(w)
	drains := cmp.Or[clock.Clock](s.Deps.BodyDrainClock, clock.Real())
	if err := controller.SetReadDeadline(drains.Now().Add(bodyDrainLimit)); err != nil {
		return func() {}
	}
	return func() { _ = controller.SetReadDeadline(time.Time{}) }
}

func expectsContinue(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Expect")), "100-continue")
}

var drainKeptHeaders = [...]string{"Deprecation", "Link", "Vary", "X-Content-Type-Options", core.TokenExpiresHeader}

func (s *server) drainBeforeAnswer(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	form := route.RefusalFormForAPI()
	limit, tooLarge := s.bodyBoundOf(&route)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		body := &drainedBody{ReadCloser: fixedTextFor(form, r.Body), ask: s.lateBodyAsk(r)}
		r.Body = body
		ctx, staleEpoch := core.WithStaleEpochAnswered(r.Context())
		handler(&drainingWriter{
			ResponseWriter: w,
			req:            r,
			form:           form,
			body:           body,
			limit:          limit,
			tooLarge:       tooLarge,
			askedContinue:  expectsContinue(r),
			staleEpoch:     staleEpoch,
			readFor:        s.readFor,
			refuse: func(refusal error) {
				core.ForgetEndedCaller(r.Context(), w.Header(), refusal)
				s.WriteAuthenticationError(w, r, refusal)
			},
		}, r.WithContext(ctx))
	}
}

func (s *server) bodyBoundOf(route *core.ApiRoute) (limit int64, tooLarge *apicode.Refused) {
	tooLarge = core.BodyLimitRefusal(route.BodyLimit)
	if tooLarge == core.ErrUploadTooLarge {
		tooLarge = core.UploadTooLarge(s.Deps.LargeFileStorage)
	}
	return route.BodyLimit.Bytes, tooLarge
}

func bodyBoundKeepsStatus(status int) bool {
	return status == http.StatusUnauthorized
}

type drainedBody struct {
	io.ReadCloser
	ask     func() error
	refusal error
	read    int64
	touched bool
	ended   bool
	failed  bool
}

func (b *drainedBody) Read(p []byte) (int, error) {
	if b.refusal != nil {
		return 0, b.refusal
	}
	n, err := b.receive(p)
	if n > 0 || err == nil || errors.Is(err, io.EOF) {
		if b.refusal = b.ask(); b.refusal != nil {
			return 0, b.refusal
		}
	}
	return n, err
}

func (b *drainedBody) receive(p []byte) (int, error) {
	b.touched = true
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	switch {
	case errors.Is(err, io.EOF):
		b.ended = true
	case err != nil:
		b.failed = true
	}
	return n, err
}

type drainedRest struct{ *drainedBody }

func (b drainedRest) Read(p []byte) (int, error) { return b.receive(p) }

func (s *server) lateBodyAsk(r *http.Request) func() error {
	asked := s.Clock().Now()
	return func() error {
		now := s.Clock().Now()
		if now.Sub(asked) < s.Deps.CredentialCheck || core.GoingMutation(r.Context()) != nil {
			return nil
		}
		asked = now
		return s.callerResolvesAgain(r)
	}
}

type fixedTextBody struct{ io.ReadCloser }

func (b fixedTextBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	return n, withFixedText(err)
}

func fixedTextFor(form refusalform.Form, body io.ReadCloser) io.ReadCloser {
	if form != refusalform.V2Problem {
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

type drainingWriter struct {
	http.ResponseWriter
	refuse        func(refusal error)
	req           *http.Request
	form          refusalform.Form
	body          *drainedBody
	limit         int64
	tooLarge      *apicode.Refused
	askedContinue bool
	staleEpoch    *atomic.Bool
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
	var err error
	unread := !body.ended && !body.failed && body.read <= w.limit && (!w.askedContinue || body.touched)
	if unread {
		lift := w.readFor(w.ResponseWriter)
		_, err = io.CopyN(io.Discard, drainedRest{body}, w.limit-body.read+1)
		if errors.Is(err, io.EOF) {
			lift()
		}
	}
	switch {
	case body.refusal != nil:
		w.replace(func() { w.refuse(body.refusal) }, body.failed)
	case body.failed:
		w.ResponseWriter.Header().Set("Connection", "close")
	case unread && err == nil && !bodyBoundKeepsStatus(status) && !w.staleEpoch.Load():
		w.replace(func() {
			apirefusal.WriteAt(w.ResponseWriter, w.req, w.form, w.tooLarge.Code, 0, w.tooLarge.Message)
		}, false)
	}
}

func (w *drainingWriter) replace(write func(), closes bool) {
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
	if closes {
		header.Set("Connection", "close")
	}
	write()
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
