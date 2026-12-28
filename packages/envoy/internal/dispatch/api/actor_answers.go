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
)

<<<<<<< OURS
func (s *server) redactHiddenActors(ctx context.Context, encoded []byte) ([]byte, bool, error) {
||||||| BASE
// redactHiddenActors replaces each session actor of a project that ctx's viewer does not see with
// the system actor that names nothing. The answer's own rows need no exception: a row the viewer
// reads belongs to a project the viewer sees. A viewer who sees every row keeps encoded itself.
func redactHiddenActors(ctx context.Context, encoded []byte) ([]byte, bool, error) {
=======
func (s *server) redactHiddenActors(ctx context.Context, encoded []byte, kept ...string) ([]byte, bool, error) {
>>>>>>> THEIRS
	if !viewerHidesRows(ctx) {
		return encoded, false, nil
	}
<<<<<<< OURS
	agents, err := contracts.FindDispatchAgents(encoded)
	if err != nil {
		return nil, false, err
	}
	viewer, _ := viewerFrom(ctx)
	hides, err := hiddenAgents(ctx, s.deps.Store.Pool, viewer, agents.Named())
	if err != nil {
		return nil, false, err
	}
	redacted, changed := agents.Hide(hides)
	return redacted, changed, nil
}

// hideClaimHolders replaces the holder of each claim in encoded whose session ctx's viewer may not see. An actor names
// its project only where its token was held to one, so redactHiddenActors leaves such a holder. A read that fails hides
// every holder and refuses nothing: the answer can be of a write that has committed.
func (s *server) hideClaimHolders(ctx context.Context, encoded []byte) ([]byte, bool) {
	viewer, held := viewerFrom(ctx)
	if held && viewerSeesEveryRow(viewer) {
		return encoded, false
	}
	holders := contracts.DispatchClaimHolders(encoded)
	if len(holders) == 0 {
		return encoded, false
	}
	sessions := make([]string, len(holders))
	for index, holder := range holders {
		sessions[index] = holder.Session
||||||| BASE
	return contracts.RedactDispatchActors(encoded, "", referenceSeen(ctx))
}

// hideClaimHolders replaces the holder of each claim in encoded whose session ctx's viewer may not see. An actor names
// its project only where its token was held to one, so redactHiddenActors leaves such a holder. A read that fails hides
// every holder and refuses nothing: the answer can be of a write that has committed.
func (s *server) hideClaimHolders(ctx context.Context, encoded []byte) ([]byte, bool) {
	viewer, held := viewerFrom(ctx)
	if held && viewerSeesEveryRow(viewer) {
		return encoded, false
	}
	holders := contracts.DispatchClaimHolders(encoded)
	if len(holders) == 0 {
		return encoded, false
	}
	sessions := make([]string, len(holders))
	for index, holder := range holders {
		sessions[index] = holder.Session
=======
	agents, err := contracts.FindDispatchAgents(encoded)
	if err != nil {
		return nil, false, err
>>>>>>> THEIRS
	}
	viewer, _ := viewerFrom(ctx)
	hides, err := hiddenAgents(ctx, s.deps.Store.Pool, viewer, agents.Named())
	if err != nil {
		return nil, false, err
	}
	redacted, changed := agents.Hide(func(agent contracts.DispatchWorkflowActor) bool {
		own := viewer.Person != "" && agentOwner(viewer, agent) == viewer.Person
		return !(own && slices.Contains(kept, agent.ID)) && hides(agent)
	})
	return redacted, changed, nil
}

func (s *server) hideSessionActors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
<<<<<<< OURS
		ctx := context.WithValue(r.Context(), askedPostsKey{}, &askedPosts{})
		r = r.WithContext(context.WithValue(ctx, askedAgentsKey{}, &askedAgents{}))
||||||| BASE
=======
		ctx := context.WithValue(r.Context(), askedPostsKey{}, &askedPosts{})
		r = r.WithContext(withNamedAgents(context.WithValue(ctx, askedAgentsKey{}, &askedAgents{})))
>>>>>>> THEIRS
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

func (w *actorAnswer) decide(status int) {
	w.decided = true
	header := w.Header()
	if w.projected || status == http.StatusNoContent || status == http.StatusNotModified || !answersJSON(header) ||
		header.Get("Content-Encoding") != "" || header.Get("Content-Disposition") != "" {
		return
	}
<<<<<<< OURS
	lazy, carried := requestViewerIn(w.request.Context())
	if !carried || lazy.hidesNothing() {
||||||| BASE
	lazy, carried := w.request.Context().Value(requestViewerKey{}).(*lazyViewer)
	if !carried || lazy.read.Load() && lazy.err == nil && viewerSeesEveryRow(lazy.viewer) {
=======
	lazy, carried := w.request.Context().Value(requestViewerKey{}).(*lazyViewer)
	if !carried || lazy.hidesNothing() {
>>>>>>> THEIRS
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
<<<<<<< OURS
	ctx := withAnswerViewer(w.request.Context())
	if lazy, carried := requestViewerIn(ctx); carried && !lazy.read.Load() &&
		w.server.deps.System != nil && (contracts.MayNameDispatchSession(w.held.Bytes()) || len(namedPosts(w.held.Bytes())) > 0 ||
		contracts.MayNameDispatchClaimant(w.held.Bytes())) {
||||||| BASE
	ctx := w.request.Context()
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried && !lazy.read.Load() &&
		w.server.deps.System != nil && (contracts.MayNameDispatchSession(w.held.Bytes()) || contracts.MayNameDispatchClaimant(w.held.Bytes())) {
		// A failed resolution leaves a viewer who sees no project, so the answer still hides.
=======
	ctx := withAnswerViewer(w.request.Context())
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried && !lazy.read.Load() &&
		w.server.deps.System != nil && (contracts.MayNameDispatchSession(w.held.Bytes()) || len(namedPosts(w.held.Bytes())) > 0 || namesPlacedAgents(ctx, w.status)) {
>>>>>>> THEIRS
		_, _ = w.server.requestViewer(ctx)
	}
<<<<<<< OURS
	redacted, changed, err := w.server.redactHiddenActors(ctx, w.held.Bytes())
	if err != nil && w.status >= http.StatusBadRequest {
		var agents contracts.DispatchAgents
		if agents, err = contracts.FindDispatchAgents(w.held.Bytes()); err == nil {
			redacted, changed = agents.Hide(namesAgent)
		}
	}
	if err == nil {
		var blanked bool
		redacted, blanked, err = w.server.hideNamedPosts(ctx, redacted)
		changed = changed || blanked
	}
	if err == nil && !w.claimsJudged {
||||||| BASE
	redacted, changed, err := redactHiddenActors(ctx, w.held.Bytes())
	if err == nil && !w.claimsJudged {
=======
	redacted, changed, err := w.server.hidePlacedAgents(ctx, w.request, w.status, w.held.Bytes())
	if err == nil {
>>>>>>> THEIRS
		var hidden bool
		redacted, hidden, err = w.server.redactHiddenActors(ctx, redacted, agentsNamedBy(w.request)...)
		changed = changed || hidden
	}
	if err != nil && w.status >= http.StatusBadRequest && !namesPlacedAgents(ctx, w.status) {
		var agents contracts.DispatchAgents
		if agents, err = contracts.FindDispatchAgents(w.held.Bytes()); err == nil {
			redacted, changed = agents.Hide(namesAgent)
		}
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

<<<<<<< OURS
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

||||||| BASE
// passProjectedAnswer tells the actorAnswer below w that the body to come has its actors hidden
// already, so finish does not parse a kept list again.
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

=======
>>>>>>> THEIRS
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
	if viewer, err := s.requestViewer(withAnswerViewer(r.Context())); err == nil && viewerSeesEveryRow(viewer) {
		return answerNotModified(w, r, etag)
	}
	answer.tagsBody = true
	w.Header().Set("ETag", etag)
	return false
}
