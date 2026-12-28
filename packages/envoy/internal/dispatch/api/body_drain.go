package api

import (
	"cmp"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

func (s *server) uploadRefusal(err error) error {
	if errors.Is(err, errUploadTooLarge) {
		return uploadTooLarge(s.deps.LargeFileStorage)
	}
	return err
}

// drainKeptHeaders are the headers of a replaced answer that say nothing of what its handler
// answered: the layers outside the handler set them for every answer.
var drainKeptHeaders = [...]string{"Deprecation", "Link", "Sunset", "Vary", "X-Content-Type-Options", tokenExpiresHeader}

func (s *server) drainBeforeAnswer(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	version, limit, tooLarge := route.Version, route.BodyLimit.Bytes, route.BodyLimit.TooLarge
	if tooLarge == errUploadTooLarge {
		tooLarge = uploadTooLarge(s.deps.LargeFileStorage)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		body := &drainedBody{ReadCloser: r.Body, ask: s.lateBodyAsk(r)}
		r.Body = body
		handler(&drainingWriter{
			ResponseWriter: w,
			version:        version,
			body:           body,
			limit:          limit,
			tooLarge:       tooLarge,
			askedContinue:  expectsContinue(r),
			readFor:        s.readFor,
			refuse: func(refusal error) {
				// Set when the token was admitted, and the answer to a refused token names no expiry.
				w.Header().Del(tokenExpiresHeader)
				s.writeAuthenticationError(w, r, refusal)
			},
		}, r)
	}
}

// drainedBody is a write's body as its layers and its handler read it. The request's caller is
// resolved before the body is read, and nothing bounds how long a client takes to send one, so ask,
// put after each read that brought bytes or the body's end, judges the caller again. Once it
// refuses, every later read fails with its refusal, which answers the write in place of whatever its
// reader made of the failed read (drainingWriter.begin).
type drainedBody struct {
	io.ReadCloser
	ask     func() error
	refusal error
	read    int64
	touched bool
	ended   bool
}

func (b *drainedBody) Read(p []byte) (int, error) {
	if b.refusal != nil {
		return 0, b.refusal
	}
	n, err := b.receive(p)
	if err == nil || errors.Is(err, io.EOF) {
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
	if err != nil {
		b.ended = true
	}
	return n, err
}

// drainedRest reads what is left of a body only to be rid of it, so it asks nothing.
type drainedRest struct{ *drainedBody }

func (b drainedRest) Read(p []byte) (int, error) { return b.receive(p) }

// lateBodyAsk is what r's body asks after each read (drainedBody): whether r's caller still
// resolves, once CredentialCheck has passed since it last did. A credential's kept answer and that
// interval together stay under the ten seconds a revoked one may go on working.
//
// An approved change of the command bar carries no credential to judge again: its caller is the
// person who approved it, and its own transaction checks that person's grant (serveGoingWrite).
func (s *server) lateBodyAsk(r *http.Request) func() error {
	asked := s.clock().Now()
	return func() error {
		now := s.clock().Now()
		if now.Sub(asked) < s.deps.CredentialCheck || goingMutation(r.Context()) != nil {
			return nil
		}
		asked = now
		return s.callerResolvesAgain(r)
	}
}

type drainingWriter struct {
	http.ResponseWriter
	refuse        func(refusal error)
	version       apiVersion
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
	var err error
	unread := !body.ended && body.read <= w.limit && (!w.askedContinue || body.touched)
	if unread {
		lift := w.readFor(w.ResponseWriter)
		_, err = io.CopyN(io.Discard, drainedRest{body}, w.limit-body.read+1)
		if errors.Is(err, io.EOF) {
			lift()
		}
	}
	lost := err != nil && !errors.Is(err, io.EOF)
	switch {
	case body.refusal != nil:
		w.replace(func() { w.refuse(body.refusal) }, lost)
	case lost:
		w.ResponseWriter.Header().Set("Connection", "close")
	case unread && err == nil && status != http.StatusUnauthorized:
		w.replace(func() {
			writeVersionedError(w.ResponseWriter, w.version, w.tooLarge.code, 0, w.tooLarge.message)
		}, false)
	}
}

// replace answers the request by write in place of its handler.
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
