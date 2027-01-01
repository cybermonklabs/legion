package api

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

const bodyDrainLimit = time.Minute

func (s *server) drainDeadline() time.Time {
	return cmp.Or[clock.Clock](s.Deps.BodyDrainClock, clock.Real()).Now().Add(bodyDrainLimit)
}

func (s *server) readFor(w http.ResponseWriter) (lift func()) {
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(s.drainDeadline()); err != nil {
		return func() {}
	}
	return func() { _ = controller.SetReadDeadline(time.Time{}) }
}

// writeFor bounds an answer that keeps a large body until its client has taken it. net/http lifts
// the deadline before the connection's next request.
func (s *server) writeFor(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(s.drainDeadline())
}

func expectsContinue(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Expect")), "100-continue")
}

var drainKeptHeaders = [...]string{"Deprecation", "Link", "Vary", "X-Content-Type-Options", core.TokenExpiresHeader}

// drainBeforeAnswer reads the rest of a request's body before its answer begins, and answers for the
// handler where the body was refused. The refusal ends the context that the handler has, which stops
// each write of the request. The answer takes the request as it came, whose own context goes on.
func (s *server) drainBeforeAnswer(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	form := route.RefusalFormForAPI()
	limit, tooLarge := s.bodyBoundOf(&route)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		ctx, end := context.WithCancelCause(r.Context())
		defer end(nil)
		body := &drainedBody{
			ReadCloser: fixedTextFor(form, r.Body),
			limit:      limit,
			ask:        s.lateBodyAsk(r),
			readFor:    func() (lift func()) { return s.readFor(w) },
			stopped:    s.largeBodyStopped(r),
			keep:       s.largeBodyKeep(r),
			enter:      s.largeBodyEntry(r),
			leave:      func() {},
			giveBack:   s.LargeBodies.GiveBack,
			end:        end,
		}
		defer body.release()
		r.Body = body
		writer := &drainingWriter{
			ResponseWriter: w,
			req:            r,
			form:           form,
			body:           body,
			limit:          limit,
			tooLarge:       tooLarge,
			askedContinue:  expectsContinue(r),
			readFor:        s.readFor,
			writeFor:       s.writeFor,
			refuse: func(refusal error) {
				core.ForgetEndedCaller(r.Context(), w.Header(), refusal)
				s.WriteAuthenticationError(w, r, refusal)
			},
		}
		handler(writer, r.WithContext(context.WithValue(ctx, arrivingBodyKey{}, body)))
		if body.refusal != nil {
			writer.begin(http.StatusServiceUnavailable)
		}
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

type arrivingBodyKey struct{}

// countsNoBody is for a request whose body is read and thrown away, so a full count does not refuse
// what the request asks about.
func countsNoBody(r *http.Request) {
	if body, ok := r.Context().Value(arrivingBodyKey{}).(*drainedBody); ok {
		body.uncounted = true
	}
}

type drainedBody struct {
	io.ReadCloser
	limit   int64
	ask     func() error
	readFor func() (lift func())
	stopped func(size int64) error
	keep    func(more, read int64) error
	kept    int64
	enter   func(size int64) (leave func(), err error)
	leave   func()
	// giveBack takes what keep counted.
	giveBack func(size int64)
	end      context.CancelCauseFunc
	refusal  error
	read     int64
	touched  bool
	ended    bool

	uncounted bool
}

// Read counts a large body by all of its bytes, also those that a keyed body or a form's file has on
// disk until its handler reads them, since the handler must not be refused for them so late. Each part
// of a counted body has a minute to arrive, or a client that stops sending would keep what it sent
// counted. A body that ends in an error waits for room too, since a form that is whole is used however
// its body ends.
func (b *drainedBody) Read(p []byte) (int, error) {
	if b.refusal != nil {
		return 0, core.RefusedBodyError{Refusal: b.refusal}
	}
	ended := b.ended
	lift := func() {}
	if b.kept > 0 && !ended {
		lift = b.readFor()
	}
	n, err := b.receive(p)
	switch {
	case errors.Is(err, io.EOF):
		lift()
	case b.kept > 0 && errors.Is(err, os.ErrDeadlineExceeded):
		return b.refuse(b.stopped(b.read))
	}
	if b.read > core.LargeBodyBytes && !b.uncounted {
		if refusal := b.keep(b.read-b.kept, b.read); refusal != nil {
			return b.refuse(refusal)
		}
		b.kept = b.read
		if err != nil && !ended && b.read <= b.limit {
			leave, refusal := b.enter(b.read)
			if refusal != nil {
				return b.refuse(refusal)
			}
			b.leave = leave
		}
	}
	if n > 0 || err == nil || errors.Is(err, io.EOF) {
		if refusal := b.ask(); refusal != nil {
			return b.refuse(refusal)
		}
	}
	return n, err
}

func (b *drainedBody) refuse(refusal error) (int, error) {
	b.refusal = refusal
	refused := core.RefusedBodyError{Refusal: refusal}
	b.end(refused)
	b.release()
	return 0, refused
}

func (b *drainedBody) release() {
	b.leave()
	b.giveBack(b.kept)
	b.leave, b.kept = func() {}, 0
}

func (b *drainedBody) receive(p []byte) (int, error) {
	b.touched = true
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if err != nil {
		b.ended = true
	}
	return n, err
}

type drainedRest struct{ *drainedBody }

func (b drainedRest) Read(p []byte) (int, error) { return b.receive(p) }

func (s *server) largeBodyKeep(r *http.Request) func(more, read int64) error {
	return func(more, read int64) error {
		err := s.LargeBodies.Keep(more)
		if err != nil {
			s.Log().Warn("dispatch: refuse a large request body, since the process keeps as many bytes of them as it may",
				"operation", core.RouteName(r.Context()), "bytes", read, "kept", s.LargeBodies.Kept())
		}
		return err
	}
}

func (s *server) largeBodyStopped(r *http.Request) func(size int64) error {
	return func(size int64) error {
		s.Log().Warn("dispatch: refuse a large request body, since the rest of it did not arrive",
			"operation", core.RouteName(r.Context()), "bytes", size)
		return core.ErrRequestBodyStopped
	}
}

// largeBodyEntry counts a form as the longest JSON body, since its files are not decoded. All of its
// bytes count toward LargeBodies.Keep. A write that a person approved in the command bar takes no room:
// its transaction holds a connection and a lock, and the bodies that have room may need them.
func (s *server) largeBodyEntry(r *http.Request) func(size int64) (leave func(), err error) {
	if core.GoingMutation(r.Context()) != nil {
		return func(int64) (func(), error) { return func() {}, nil }
	}
	return func(size int64) (func(), error) {
		counted := size
		if core.JsonContentTypeRefusal(r) != nil {
			counted = min(size, core.MaxJSONRequestBytes)
		}
		asked := s.Clock().Now()
		leave, err := s.LargeBodies.Enter(r.Context(), counted)
		if errors.Is(err, core.ErrRequestBodiesBusy) {
			s.Log().Warn("dispatch: refuse a large request body, since others hold all the room for them",
				"operation", core.RouteName(r.Context()), "bytes", size, "waited", s.Clock().Now().Sub(asked))
		}
		return leave, err
	}
}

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

type drainingWriter struct {
	http.ResponseWriter
	refuse        func(refusal error)
	req           *http.Request
	form          apirefusal.Form
	body          *drainedBody
	limit         int64
	tooLarge      *apicode.Refused
	askedContinue bool
	readFor       func(http.ResponseWriter) (lift func())
	writeFor      func(http.ResponseWriter)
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
	unread := !body.ended && body.read <= w.limit && (!w.askedContinue || body.touched)
	if unread {
		lift := w.readFor(w.ResponseWriter)
		_, err = io.CopyN(io.Discard, drainedRest{body}, w.limit-body.read+1)
		if errors.Is(err, io.EOF) {
			lift()
		}
	}
	if body.kept > 0 {
		w.writeFor(w.ResponseWriter)
	}
	lost := err != nil && !errors.Is(err, io.EOF)
	switch {
	case body.refusal != nil:
		w.replace(func() { w.refuse(body.refusal) }, lost)
	case lost:
		w.ResponseWriter.Header().Set("Connection", "close")
	case unread && err == nil && !bodyBoundKeepsStatus(status):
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
