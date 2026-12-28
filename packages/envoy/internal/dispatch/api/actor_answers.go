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
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

func (s *server) redactHiddenActors(ctx context.Context, encoded []byte, kept ...string) ([]byte, bool, error) {
	if !viewerHidesRows(ctx) {
		return encoded, false, nil
	}
	agents, err := contracts.FindDispatchAgents(encoded)
	if err != nil {
		return nil, false, err
	}
	viewer := viewerFrom(ctx)
	judge, err := judgeAgents(ctx, s.deps.Store.Pool, viewer, agents.Named())
	if err != nil {
		return nil, false, err
	}
	redacted, changed := agents.HideAndUntitle(func(agent contracts.DispatchWorkflowActor) bool {
		own := viewer.Person != "" && agentOwner(viewer, agent) == viewer.Person
		return !(own && slices.Contains(kept, agent.ID)) && judge.hides(agent)
	}, judge.untitled)
	return redacted, changed, nil
}

// hideClaimHolders replaces the holder of each claim in encoded whose session ctx's viewer may not see. An actor names
// its project only where its token was held to one, so redactHiddenActors leaves such a holder. A read that fails hides
// every holder and refuses nothing: the answer can be of a write that has committed.
func (s *server) hideClaimHolders(ctx context.Context, encoded []byte) ([]byte, bool) {
	if !contracts.MayNameDispatchClaimant(encoded) {
		return encoded, false
	}
	viewer := viewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return encoded, false
	}
	holders := contracts.DispatchClaimHolders(encoded)
	if len(holders) == 0 {
		return encoded, false
	}
	sessions := make([]string, len(holders))
	for index, holder := range holders {
		sessions[index] = holder.Session
	}
	seen, err := s.projectVisibleSessions(ctx, sessions, viewer)
	if err != nil && ctx.Err() == nil {
		s.log().WarnContext(ctx, "dispatch: answered without the holders of its claims, whose sessions could not be read", "error", err)
	}
	return contracts.HideDispatchClaimHolders(encoded, holders, func(session string) bool { return !seen[session] })
}

// hideSessionActors holds each JSON answer until next returns and hides the session actors that
// its reader may not see, and the holders of its claims. Handlers write JSON through WriteJSON,
// through the keyed layer and as raw bytes, so the rule stands on the writer, where a new field
// that carries an actor or a claim is covered without a call of its own.
func (s *server) hideSessionActors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), askedPostsKey{}, &askedPosts{})
		r = r.WithContext(withNamedAgents(context.WithValue(ctx, askedAgentsKey{}, &askedAgents{})))
		answer := &actorAnswer{ResponseWriter: w, server: s, request: r}
		next(answer, r)
		answer.finish()
	}
}

type actorAnswer struct {
	http.ResponseWriter
	server       *server
	request      *http.Request
	status       int
	decided      bool
	projected    bool
	claimsJudged bool
	tagsBody     bool
	held         *bytes.Buffer
}

func (w *actorAnswer) decide(status int) {
	w.decided = true
	header := w.Header()
	if w.projected || status == http.StatusNoContent || status == http.StatusNotModified || !answersJSON(header) ||
		header.Get("Content-Encoding") != "" || header.Get("Content-Disposition") != "" {
		return
	}
	lazy, carried := requestViewerIn(w.request.Context())
	if !carried || lazy.hidesNothing() || !lazy.read.Load() && w.server.deps.System == nil {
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
	redacted, changed, err := w.server.hideNamed(w.request, w.status, w.held.Bytes())
	if err == nil && !w.claimsJudged {
		var hidden bool
		redacted, hidden = w.server.hideClaimHolders(withAnswerViewer(w.request.Context()), redacted)
		changed = changed || hidden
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

func (s *server) hideNamed(r *http.Request, status int, encoded []byte) ([]byte, bool, error) {
	ctx := withAnswerViewer(r.Context())
	placed := namesPlacedAgents(ctx, status)
	if !placed && !contracts.MayNameDispatchSession(encoded) && len(namedPosts(encoded)) == 0 {
		return encoded, false, nil
	}
	redacted, changed, err := s.hidePlacedAgents(ctx, r, status, encoded)
	if err == nil {
		var hidden bool
		redacted, hidden, err = s.redactHiddenActors(ctx, redacted, agentsNamedBy(r)...)
		changed = changed || hidden
	}
	if err != nil && status >= http.StatusBadRequest && !placed {
		var agents contracts.DispatchAgents
		if agents, err = contracts.FindDispatchAgents(encoded); err == nil {
			redacted, changed = agents.HideAndUntitle(namesAgent, namesAgent)
		}
	}
	if err != nil {
		return nil, false, err
	}
	redacted, blanked, err := s.hideNamedPosts(ctx, redacted)
	return redacted, changed || blanked, err
}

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

func passProjectedAnswer(w http.ResponseWriter) {
	if answer := actorAnswerBelow(w); answer != nil {
		answer.projected = true
	}
}

// passJudgedClaims tells the actorAnswer below w that the body to come has the holders of its claims
// hidden already, so finish does not read their sessions again.
func passJudgedClaims(w http.ResponseWriter) {
	if answer := actorAnswerBelow(w); answer != nil {
		answer.claimsJudged = true
	}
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

// bodyNotModified is answerNotModified for a tag of the body as its handler built it. What the reader may see of that
// body can change while the body stays, so where a row can be hidden from them, finish tags and compares what remains.
func (s *server) bodyNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	answer := actorAnswerBelow(w)
	if answer == nil {
		return answerNotModified(w, r, etag)
	}
	if viewer, err := s.requestViewer(withAnswerViewer(r.Context())); err == nil && access.SeesEveryRow(viewer) {
		return answerNotModified(w, r, etag)
	}
	answer.tagsBody = true
	w.Header().Set("ETag", etag)
	return false
}
