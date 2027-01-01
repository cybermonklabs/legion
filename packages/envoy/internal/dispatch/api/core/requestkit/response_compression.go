package requestkit

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// command sets it around its whole root handler too (refuseContentSniffing), which is what
func CompressAnswers(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !core.AcceptsEncoding(r.Header.Get("Accept-Encoding"), core.CompressedEncoding) {
			handler(&typedWriter{ResponseWriter: w}, r)
			return
		}
		answer := &compressingWriter{ResponseWriter: w}
		defer answer.release()
		handler(answer, r)
		if err := answer.finish(); err != nil {
			if accesslog.MarkClosedByClient(w) {
				return
			}
			accesslog.NoteStreamEnd(r.Context(), accesslog.StreamEndWrite)
			panic(http.ErrAbortHandler)
		}
	}
}

func CompressibleAnswer(header http.Header) bool {
	if header.Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	mediaType = strings.TrimSpace(mediaType)
	return strings.EqualFold(mediaType, "application/json") ||
		(len(mediaType) > len("+json") && strings.EqualFold(mediaType[len(mediaType)-len("+json"):], "+json"))
}

type compressingWriter struct {
	http.ResponseWriter
	status  int
	held    []byte
	gzip    *gzip.Writer
	settled bool
	err     error
}

func (w *compressingWriter) pass(body []byte, compress bool) (int, error) {
	held := 0
	if !w.settled {
		w.settled = true
		if compress {
			w.Header().Del("Content-Length")
			w.Header().Set("Content-Encoding", core.CompressedEncoding)
			w.gzip = core.AcquireGzip(w.ResponseWriter)
		}
		status := w.status
		if status == 0 {
			status = http.StatusOK
		}
		if core.AnswerNamesNoType(w.Header(), status) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.ResponseWriter.WriteHeader(status)
		if len(w.held) > 0 {
			held = len(w.held)
			body = append(w.held, body...)
			w.held = nil
		}
	}
	if w.err != nil {
		return 0, w.err
	}
	if len(body) == 0 {
		return 0, nil
	}
	if w.gzip == nil {
		written, err := w.ResponseWriter.Write(body)
		return max(written-held, 0), err
	}
	written, err := w.gzip.Write(body)
	if err != nil {
		w.err = err
	}
	return max(written-held, 0), err
}

type typedWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *typedWriter) WriteHeader(status int) {
	if !w.wrote && status >= http.StatusOK {
		w.wrote = true
		if core.AnswerNamesNoType(w.Header(), status) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *typedWriter) Write(body []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
		if core.AnswerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	return w.ResponseWriter.Write(body)
}

func (w *typedWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.wrote {
		w.wrote = true
		if core.AnswerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(w.ResponseWriter, body)
}

func (w *typedWriter) FlushError() error {
	if !w.wrote {
		w.wrote = true
		if core.AnswerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *typedWriter) Flush() {
	_ = w.FlushError()
}

func (w *typedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	w.wrote = true
	return hijacker.Hijack()
}

func (w *typedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *compressingWriter) WriteHeader(status int) {
	if w.settled || status < http.StatusOK {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status == 0 {
		w.status = status
	}
	if !CompressibleAnswer(w.Header()) {
		_, _ = w.pass(nil, false)
	}
}

func (w *compressingWriter) Write(body []byte) (int, error) {
	if w.settled {
		return w.pass(body, false)
	}
	if !CompressibleAnswer(w.Header()) {
		return w.pass(body, false)
	}
	if len(w.held)+len(body) >= core.CompressibleMinimum {
		return w.pass(body, true)
	}
	if w.held == nil {
		w.held = make([]byte, 0, core.CompressibleMinimum)
	}
	w.held = append(w.held, body...)
	return len(body), nil
}

func (w *compressingWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.settled && CompressibleAnswer(w.Header()) {
		return io.Copy(core.WriteOnly{Writer: w}, body)
	}
	if !w.settled {
		_, _ = w.pass(nil, false)
	}
	if w.gzip != nil {
		return io.Copy(core.WriteOnly{Writer: w.gzip}, body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(core.WriteOnly{Writer: w.ResponseWriter}, body)
}

func (w *compressingWriter) FlushError() error {
	if !w.settled {
		if _, err := w.pass(nil, CompressibleAnswer(w.Header()) && len(w.held) >= core.CompressibleMinimum); err != nil {
			return err
		}
	}
	if w.gzip != nil {
		if w.err != nil {
			return w.err
		}
		if err := w.gzip.Flush(); err != nil {
			w.err = err
			return err
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *compressingWriter) Flush() {
	_ = w.FlushError()
}

func (w *compressingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	if !w.settled && (w.status != 0 || len(w.held) > 0) {
		_, _ = w.pass(nil, false)
	}
	w.settled = true
	return hijacker.Hijack()
}

func (w *compressingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *compressingWriter) release() {
	if w.gzip != nil {
		core.ReleaseGzip(w.gzip)
		w.gzip = nil
	}
}

func (w *compressingWriter) finish() error {
	if w.gzip != nil {
		err := w.gzip.Close()
		core.ReleaseGzip(w.gzip)
		w.gzip = nil
		if err != nil && w.err == nil {
			w.err = err
		}
		return w.err
	}
	if !w.settled {
		_, err := w.pass(nil, false)
		return err
	}
	return w.err
}
