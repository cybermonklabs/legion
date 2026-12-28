package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

// redactHiddenActors replaces each session actor of a project that ctx's viewer does not see with
// the system actor that names nothing. The answer's own rows need no exception: a row the viewer
// reads belongs to a project the viewer sees. A viewer who sees every row keeps encoded itself.
func redactHiddenActors(ctx context.Context, encoded []byte) ([]byte, bool, error) {
	if !viewerHidesRows(ctx) {
		return encoded, false, nil
	}
	return contracts.RedactDispatchActors(encoded, "", referenceSeen(ctx))
}

// hideSessionActors holds each JSON answer until next returns and hides the session actors and the
// ids of messages that its reader may not see. Handlers write JSON through WriteJSON, through the
// keyed layer and as raw bytes, so the rule stands on the writer, where a new field that carries an
// actor is covered without a call of its own.
func (s *server) hideSessionActors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), askedPostsKey{}, &askedPosts{}))
		answer := &actorAnswer{ResponseWriter: w, server: s, request: r}
		next(answer, r)
		answer.finish()
	}
}

type actorAnswer struct {
	http.ResponseWriter
	server    *server
	request   *http.Request
	status    int
	decided   bool
	projected bool
	tagsBody  bool
	held      *bytes.Buffer
}

// decide holds a JSON body for finish. A file a person uploaded goes out as it is stored, even one
// whose type is JSON, and so does an answer already compressed: both name themselves in a header.
func (w *actorAnswer) decide(status int) {
	w.decided = true
	header := w.Header()
	if w.projected || status == http.StatusNoContent || status == http.StatusNotModified || !answersJSON(header) ||
		header.Get("Content-Encoding") != "" || header.Get("Content-Disposition") != "" {
		return
	}
	lazy, carried := w.request.Context().Value(requestViewerKey{}).(*lazyViewer)
	if !carried || lazy.read.Load() && lazy.err == nil && viewerSeesEveryRow(lazy.viewer) {
		return
	}
	w.status = status
	w.held = heldAnswers.Get().(*bytes.Buffer)
	w.held.Reset()
}

func (w *actorAnswer) WriteHeader(status int) {
	if status >= http.StatusOK && !w.decided {
		w.decide(status)
	}
	if w.held == nil || status < http.StatusOK {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *actorAnswer) Write(body []byte) (int, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.held != nil {
		return w.held.Write(body)
	}
	return w.ResponseWriter.Write(body)
}

func (w *actorAnswer) ReadFrom(body io.Reader) (int64, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.held != nil {
		return w.held.ReadFrom(body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(writeOnly{w.ResponseWriter}, body)
}

// FlushError sends nothing while the body is held, since finish sends it whole.
func (w *actorAnswer) FlushError() error {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.held != nil {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *actorAnswer) Flush() {
	_ = w.FlushError()
}

func (w *actorAnswer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	w.finish()
	w.decided = true
	return hijacker.Hijack()
}

func (w *actorAnswer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *actorAnswer) finish() {
	if w.held == nil {
		return
	}
	ctx := w.request.Context()
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried && !lazy.read.Load() &&
		w.server.deps.System != nil && (contracts.MayNameDispatchSession(w.held.Bytes()) || len(namedPosts(w.held.Bytes())) > 0 || namesPlacedAgents(ctx, w.status)) {
		// A failed resolution leaves a viewer who sees no project, so the answer still hides.
		_, _ = w.server.requestViewer(ctx)
	}
	redacted, changed, err := w.server.hidePlacedAgents(ctx, w.request, w.status, w.held.Bytes())
	if err == nil {
		var hidden bool
		redacted, hidden, err = redactHiddenActors(ctx, redacted)
		changed = changed || hidden
	}
	if err == nil {
		var blanked bool
		redacted, blanked, err = w.server.hideNamedPosts(ctx, redacted)
		changed = changed || blanked
	}
	header := w.Header()
	switch {
	case err != nil:
		header.Del("Content-Length")
		header.Del("ETag")
		header.Del("Cache-Control")
		w.server.writeHandlerError(w.ResponseWriter, w.request, fmt.Errorf("hide the session actors of %s: %w", w.request.URL.Path, err))
	case (changed || w.tagsBody) && w.status == http.StatusOK && header.Get("ETag") != "" && w.retagged(redacted):
	default:
		if changed {
			header.Del("Content-Length")
		}
		w.ResponseWriter.WriteHeader(w.status)
		if len(redacted) > 0 {
			if _, err := w.ResponseWriter.Write(redacted); err != nil {
				slog.Warn("dispatch: write json failed", "error", err)
			}
		}
	}
	if w.held.Cap() <= heldAnswerPoolBytes {
		heldAnswers.Put(w.held)
	}
	w.held = nil
}

// retagged replaces the tag that the handler took of the body before the actors were hidden, and
// reports whether the reader already holds the body that remains.
func (w *actorAnswer) retagged(redacted []byte) bool {
	header := w.Header()
	header.Del("Content-Length")
	contentType := header["Content-Type"]
	header.Del("Content-Type")
	sum := sha256.Sum256(redacted)
	if answerNotModified(w.ResponseWriter, w.request, quotedTag(sum[:])) {
		return true
	}
	header["Content-Type"] = contentType
	return false
}

// passProjectedAnswer tells the actorAnswer below w that the body to come has its actors hidden
// already, so finish does not parse a kept list again.
func passProjectedAnswer(w http.ResponseWriter) {
	if answer := actorAnswerBelow(w); answer != nil {
		answer.projected = true
	}
}

// bodyNotModified is answerNotModified for a tag of the body as its handler built it. What the reader may see of that
// body can change while the body stays, so where a row can be hidden from them, finish tags and compares what remains.
func (s *server) bodyNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	answer := actorAnswerBelow(w)
	if answer == nil {
		return answerNotModified(w, r, etag)
	}
	if viewer, err := s.requestViewer(r.Context()); err == nil && viewerSeesEveryRow(viewer) {
		return answerNotModified(w, r, etag)
	}
	answer.tagsBody = true
	w.Header().Set("ETag", etag)
	return false
}

func actorAnswerBelow(w http.ResponseWriter) *actorAnswer {
	for {
		if answer, ok := w.(*actorAnswer); ok {
			return answer
		}
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = wrapped.Unwrap()
	}
}
