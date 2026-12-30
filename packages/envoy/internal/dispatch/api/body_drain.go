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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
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

var drainKeptHeaders = [...]string{"Deprecation", "Link", "Sunset", core.TokenExpiresHeader}

func (s *server) drainBeforeAnswer(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	version := route.Version
	limit, tooLarge := s.bodyBoundOf(&route)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			handler(w, r)
			return
		}
		body := &drainedBody{ReadCloser: r.Body}
		r.Body = body
		handler(&drainingWriter{
			ResponseWriter: w,
			version:        version,
			body:           body,
			limit:          limit,
			tooLarge:       tooLarge,
			askedContinue:  expectsContinue(r),
			readFor:        s.readFor,
			logger:         errorlines.Logger(r.Context(), s.Deps.ErrorLines),
		}, r)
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
	read    int64
	touched bool
	ended   bool
	failed  bool
}

func (b *drainedBody) Read(p []byte) (int, error) {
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

type drainingWriter struct {
	http.ResponseWriter
	version       core.ApiVersion
	logger        *slog.Logger
	body          *drainedBody
	limit         int64
	tooLarge      *apicode.Refused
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
	if body.failed {
		w.ResponseWriter.Header().Set("Connection", "close")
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
	case bodyBoundKeepsStatus(status):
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
	core.WriteVersionedError(w.ResponseWriter, w.logger, w.version, w.tooLarge.Code, 0, w.tooLarge.Message)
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
