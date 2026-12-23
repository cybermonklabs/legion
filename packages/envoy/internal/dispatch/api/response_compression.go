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
		handler(answer, r)
		answer.finish()
	}
}

// AcceptsEncoding reads an Accept-Encoding header and reports whether the caller takes coding:
// coding named with any weight above zero, or `*` with one where coding is not named.
// `coding;q=0` is a refusal and outranks a `*` beside it (RFC 9110 §12.5.3). This layer asks it
// for gzip, and the static handler for br and gzip (routes.serveAsset).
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

// Write names the type for a handler that writes a body without a status of its own, which
// net/http answers 200 for.
func (w *typedWriter) Write(body []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
		if answerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	return w.ResponseWriter.Write(body)
}

// ReadFrom, Flush and Hijack are forwarded so wrapping costs a handler none of the interfaces
// net/http's own writer offers it: the event stream flushes, an upgrade hijacks, and a file's
// bytes are copied with ReadFrom. Each names the media type first, since each can be the moment
// the answer's head goes out.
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

func (w *typedWriter) Flush() {
	if !w.wrote {
		w.wrote = true
		if answerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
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

// Write holds the answer's first bytes until they are worth compressing. A body that arrives in
// one piece, as json.Encoder writes it, is never copied into the held buffer at all.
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

// ReadFrom keeps the server's own copy (sendfile, and its buffer reuse) for an answer that is not
// compressed, so an artifact download still streams as it did (accesslog.recorder.ReadFrom).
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

// Flush sends what the answer has so far, which makes the choice if it is still open: a handler
// that flushes has bytes it wants on the wire now, and below the threshold they go as they are.
func (w *compressingWriter) Flush() {
	if !w.settled {
		_, _ = w.pass(nil, compressibleAnswer(w.Header()) && len(w.held) >= compressibleMinimum)
	}
	if w.gzip != nil && w.err == nil {
		if err := w.gzip.Flush(); err != nil {
			w.err = err
		}
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack hands over the connection for a handler that writes its own answer on it, the websocket
// upgrade. Nothing of such an answer is compressed, and whatever the handler held before taking
// the connection goes out as it was written.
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

// Unwrap gives http.ResponseController the server's own writer, so a handler that moves its
// connection's deadlines reaches it through this wrapper (accesslog.recorder.Unwrap).
func (w *compressingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *compressingWriter) finish() {
	if w.gzip != nil {
		if err := w.gzip.Close(); err != nil && w.err == nil {
			w.err = err
		}
		releaseGzip(w.gzip)
		w.gzip = nil
		return
	}
	if !w.settled {
		_, _ = w.pass(nil, false)
	}
}
