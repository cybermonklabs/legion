package requestkit

import (
	"bufio"
	"bytes"
	"crypto/sha256"

	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

func TagAnswers(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &taggingWriter{ResponseWriter: w}
		defer func() {
			if answer.held != nil {
				answer.releaseHeld()
			}
		}()
		handler(answer, r)
		var ifNoneMatch []string
		if CallerAllowsNotModified(r.Context(), r.Header) {
			ifNoneMatch = r.Header.Values("If-None-Match")
		}
		answer.finish(ifNoneMatch)
	}
}

type taggingWriter struct {
	http.ResponseWriter
	decided bool
	holding bool
	held    *bytes.Buffer
}

var heldAnswers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

const heldAnswerPoolBytes = 1 << 20

func HoldAnswer() *bytes.Buffer {
	held := heldAnswers.Get().(*bytes.Buffer)
	held.Reset()
	return held
}

func ReleaseAnswer(held *bytes.Buffer) {
	if held.Cap() <= heldAnswerPoolBytes {
		heldAnswers.Put(held)
	}
}

func (w *taggingWriter) releaseHeld() {
	ReleaseAnswer(w.held)
	w.held = nil
}

func (w *taggingWriter) decide(status int) bool {
	w.decided = true
	header := w.Header()
	if header.Get("ETag") != "" {
		if status == http.StatusOK || status == http.StatusNotModified {
			revalidateEachUse(header)
		}
		return false
	}
	w.holding = status == http.StatusOK && answersJSON(header)
	if w.holding {
		w.held = HoldAnswer()
	}
	return w.holding
}

func revalidateEachUse(header http.Header) {
	if header.Get("Cache-Control") == "" {
		header.Set("Cache-Control", documentkit.TaggedAnswerCacheControl)
	}
}

func answersJSON(header http.Header) bool {
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "application/json")
}

func (w *taggingWriter) WriteHeader(status int) {
	switch {
	case status < http.StatusOK:
		w.ResponseWriter.WriteHeader(status)
	case !w.decided:
		if !w.decide(status) {
			w.ResponseWriter.WriteHeader(status)
		}
	case !w.holding:
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *taggingWriter) Write(body []byte) (int, error) {
	if w.decided && len(body) == 0 {
		return 0, nil
	}
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return w.held.Write(body)
	}
	if core.AnswerNamesNoType(w.Header(), http.StatusOK) {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	return w.ResponseWriter.Write(body)
}

func (w *taggingWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return w.held.ReadFrom(body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(core.WriteOnly{Writer: w.ResponseWriter}, body)
}

func (w *taggingWriter) FlushError() error {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *taggingWriter) Flush() {
	_ = w.FlushError()
}

func (w *taggingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	if w.holding {
		w.holding = false
		if core.AnswerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.ResponseWriter.WriteHeader(http.StatusOK)
		_, _ = w.ResponseWriter.Write(w.held.Bytes())
		w.releaseHeld()
	}
	w.decided = true
	return hijacker.Hijack()
}

func (w *taggingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *taggingWriter) finish(ifNoneMatch []string) {
	if !w.holding {
		return
	}
	w.holding = false
	body := w.held.Bytes()
	sum := sha256.Sum256(body)
	tag := core.QuotedTag(sum[:])
	header := w.Header()
	header.Set("ETag", tag)
	revalidateEachUse(header)
	if core.IfNoneMatchMatches(ifNoneMatch, tag) {
		header.Del("Content-Type")
		header.Del("Content-Encoding")
		header.Del("Content-Length")
		w.ResponseWriter.WriteHeader(http.StatusNotModified)
		w.releaseHeld()
		return
	}
	if core.AnswerNamesNoType(header, http.StatusOK) {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.ResponseWriter.WriteHeader(http.StatusOK)
	if len(body) > 0 {
		_, _ = w.ResponseWriter.Write(body)
	}
	w.releaseHeld()
}
