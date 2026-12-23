package api

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

const taggedAnswerCacheControl = "private, no-cache"

func (route apiRoute) tagsItsAnswers() bool {
	return route.Method == http.MethodGet && route.Shape.NoETag == "" &&
		(route.Version == apiV2 || route.Shape.TaggedAtV1 != "")
}

func ifNoneMatchMatches(values []string, tag string) bool {
	if tag == "" {
		return false
	}
	if len(values) == 1 && strings.Trim(values[0], " \t") == "*" {
		return true
	}
	want := strings.TrimPrefix(tag, "W/")
	matched := false
	for _, value := range values {
		for rest := strings.TrimLeft(value, " \t"); rest != ""; rest = strings.TrimLeft(rest, " \t") {
			if rest[0] == ',' {
				rest = rest[1:]
				continue
			}
			opaque, after, ok := cutEntityTag(rest)
			if !ok {
				return false
			}
			matched = matched || opaque == want
			rest = strings.TrimLeft(after, " \t")
			if rest != "" && rest[0] != ',' {
				return false
			}
		}
	}
	return matched
}

func cutEntityTag(field string) (opaque, rest string, ok bool) {
	field = strings.TrimPrefix(field, "W/")
	if field == "" || field[0] != '"' {
		return "", "", false
	}
	for end := 1; end < len(field); end++ {
		switch c := field[end]; {
		case c == '"':
			return field[:end+1], field[end+1:], true
		case c < 0x21 || c == 0x7f:
			return "", "", false
		}
	}
	return "", "", false
}

func tagAnswers(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &taggingWriter{ResponseWriter: w}
		handler(answer, r)
		answer.finish(r.Header.Values("If-None-Match"))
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

func (w *taggingWriter) releaseHeld() {
	if w.held.Cap() <= heldAnswerPoolBytes {
		heldAnswers.Put(w.held)
	}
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
		w.held = heldAnswers.Get().(*bytes.Buffer)
		w.held.Reset()
	}
	return w.holding
}

func revalidateEachUse(header http.Header) {
	if header.Get("Cache-Control") == "" {
		header.Set("Cache-Control", taggedAnswerCacheControl)
	}
}

func quotedTag(sum []byte) string {
	var quoted [2 + 2*sha256.Size]byte
	quoted[0], quoted[len(quoted)-1] = '"', '"'
	hex.Encode(quoted[1:len(quoted)-1], sum)
	return string(quoted[:])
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

// Write holds a held answer's body and passes every other body on as it comes.
func (w *taggingWriter) Write(body []byte) (int, error) {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return w.held.Write(body)
	}
	if answerNamesNoType(w.Header(), http.StatusOK) {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	return w.ResponseWriter.Write(body)
}

// ReadFrom holds a held answer's body as Write does, and hands every other body to the server's
// own copy (sendfile, and its buffer reuse), so a file's bytes still stream as they did
// (accesslog.recorder.ReadFrom, compressingWriter.ReadFrom).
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
	return io.Copy(writeOnly{w.ResponseWriter}, body)
}

// FlushError sends what the answer has so far, but for a held answer, whose bytes go out only once
// they are whole and tagged, and answers the inner writer's flush failure so that
// http.ResponseController.Flush sees it through this layer. It is written here, rather than left
// to http.ResponseController's Unwrap, so that a flush never reaches the connection while the
// answer is held: compressingWriter flushes through http.ResponseController after every flush of
// its compressor. A flush before any status sends the head of a 200, so it decides as a Write
// would.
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

// Hijack hands over the connection for a handler that writes its own answer on it. Whatever was
// held before that goes out first, untagged, as it was written, as compressingWriter sends what it
// held.
func (w *taggingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	if w.holding {
		w.holding = false
		if answerNamesNoType(w.Header(), http.StatusOK) {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.ResponseWriter.WriteHeader(http.StatusOK)
		_, _ = w.ResponseWriter.Write(w.held.Bytes())
		w.releaseHeld()
	}
	w.decided = true
	return hijacker.Hijack()
}

// Unwrap gives http.ResponseController the server's own writer for all but Flush, so a handler
// that moves its connection's deadlines reaches it through this wrapper
// (accesslog.recorder.Unwrap).
func (w *taggingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *taggingWriter) finish(ifNoneMatch []string) {
	if !w.holding {
		return
	}
	w.holding = false
	body := w.held.Bytes()
	sum := sha256.Sum256(body)
	tag := quotedTag(sum[:])
	header := w.Header()
	header.Set("ETag", tag)
	revalidateEachUse(header)
	if ifNoneMatchMatches(ifNoneMatch, tag) {
		header.Del("Content-Type")
		header.Del("Content-Encoding")
		header.Del("Content-Length")
		w.ResponseWriter.WriteHeader(http.StatusNotModified)
		w.releaseHeld()
		return
	}
	if answerNamesNoType(header, http.StatusOK) {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.ResponseWriter.WriteHeader(http.StatusOK)
	if len(body) > 0 {
		_, _ = w.ResponseWriter.Write(body)
	}
	w.releaseHeld()
}
