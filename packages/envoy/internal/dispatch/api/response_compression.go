package api

import (
	"bufio"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	compressedEncoding  = "gzip"
	compressibleMinimum = 1024
)

// command sets it around its whole root handler too (refuseContentSniffing), which is what
func compressAnswers(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !AcceptsEncoding(r.Header.Get("Accept-Encoding"), compressedEncoding) {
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

func AcceptsEncoding(header, coding string) bool {
	if header == "" {
		return false
	}
	wildcard := false
	for rest := header; rest != ""; {
		var field string
		field, rest, _ = strings.Cut(rest, ",")
		name, parameters, _ := strings.Cut(field, ";")
		name = strings.TrimSpace(name)
		switch {
		case strings.EqualFold(name, coding):
			return !refusedWeight(parameters)
		case name == "*":
			wildcard = !refusedWeight(parameters)
		}
	}
	return wildcard
}

func refusedWeight(parameters string) bool {
	for rest := parameters; rest != ""; {
		var parameter string
		parameter, rest, _ = strings.Cut(rest, ";")
		name, value, found := strings.Cut(parameter, "=")
		if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
			continue
		}
		weight, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return err == nil && weight <= 0
	}
	return false
}

func compressibleAnswer(header http.Header) bool {
	if header.Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	mediaType = strings.TrimSpace(mediaType)
	return strings.EqualFold(mediaType, "application/json") ||
		(len(mediaType) > len("+json") && strings.EqualFold(mediaType[len(mediaType)-len("+json"):], "+json"))
}

const answerCompressionLevel = gzip.BestSpeed

var gzipWriters = sync.Pool{New: func() any {
	writer, _ := gzip.NewWriterLevel(io.Discard, answerCompressionLevel)
	return writer
}}

func acquireGzip(w io.Writer) *gzip.Writer {
	writer := gzipWriters.Get().(*gzip.Writer)
	writer.Reset(w)
	return writer
}

func releaseGzip(writer *gzip.Writer) {
	writer.Reset(io.Discard)
	gzipWriters.Put(writer)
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
			w.Header().Set("Content-Encoding", compressedEncoding)
			w.gzip = acquireGzip(w.ResponseWriter)
		}
		status := w.status
		if status == 0 {
			status = http.StatusOK
		}
		if answerNamesNoType(w.Header(), status) {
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

func answerNamesNoType(header http.Header, status int) bool {
	if status == http.StatusNoContent || status == http.StatusNotModified {
		return false
	}
	return header.Get("Content-Type") == ""
}

type typedWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *typedWriter) WriteHeader(status int) {
	if !w.wrote && status >= http.StatusOK {
		w.wrote = true
		if answerNamesNoType(w.Header(), status) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *typedWriter) Write(body []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
		if answerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	return w.ResponseWriter.Write(body)
}

func (w *typedWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.wrote {
		w.wrote = true
		if answerNamesNoType(w.Header(), http.StatusOK) {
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
		if answerNamesNoType(w.Header(), http.StatusOK) {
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
	if !compressibleAnswer(w.Header()) {
		_, _ = w.pass(nil, false)
	}
}

func (w *compressingWriter) Write(body []byte) (int, error) {
	if w.settled {
		return w.pass(body, false)
	}
	if !compressibleAnswer(w.Header()) {
		return w.pass(body, false)
	}
	if len(w.held)+len(body) >= compressibleMinimum {
		return w.pass(body, true)
	}
	if w.held == nil {
		w.held = make([]byte, 0, compressibleMinimum)
	}
	w.held = append(w.held, body...)
	return len(body), nil
}

func (w *compressingWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.settled && compressibleAnswer(w.Header()) {
		return io.Copy(writeOnly{w}, body)
	}
	if !w.settled {
		_, _ = w.pass(nil, false)
	}
	if w.gzip != nil {
		return io.Copy(writeOnly{w.gzip}, body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(writeOnly{w.ResponseWriter}, body)
}

type writeOnly struct{ io.Writer }

func (w *compressingWriter) FlushError() error {
	if !w.settled {
		if _, err := w.pass(nil, compressibleAnswer(w.Header()) && len(w.held) >= compressibleMinimum); err != nil {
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
		releaseGzip(w.gzip)
		w.gzip = nil
	}
}

func (w *compressingWriter) finish() error {
	if w.gzip != nil {
		err := w.gzip.Close()
		releaseGzip(w.gzip)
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
