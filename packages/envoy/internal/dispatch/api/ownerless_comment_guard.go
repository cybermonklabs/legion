package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// refuseOwnerlessComment is the first run of the refusal of a comment with no issue and no
// document, on every route whose {id} names a comment (an idRoute of kind comment), each method,
// read and write: where that comment has no issue and no document, it answers 403
// THREAD_FORBIDDEN and nothing of the route runs.
//
// No write of this build makes such a comment, but a later build writes a post to one session as a
// comment that has neither, into the database this build serves beside it while that build rolls out
// and after a rollback to this one. This build holds no rule of who reads such a post, and a route of
// a comment answers the comment whole, a write's answer among them (a state put that changes nothing
// reads it under no lock), so it answers none of them, as a direct message's read refuses a session
// outside its conversation (readableThreadAs).
//
// The sight gate mounts it on the path it holds to the route's class (holdToSight): inside the
// prefix layer, so it reads the comment a short id names, and inside a write's login, sign-in and
// session checks; just before the gate's own read, which once a project is private answers every
// caller but the server its 404 for such a comment, read by a client as a deleted post where the
// later build answers 200; and outside the project check, the delegated-write gate, the run check,
// the body's decoder, the authority gates, the keyed layer and the handler, so it reads no body and
// looks up no key. A project-scoped credential's write, which the gate leaves to the project check,
// never meets it: that check refuses a write of a row that belongs to no project. It reads the
// caller first, as the gate does (requestViewerOf), which then reuses that read: a credential that
// does not resolve gets the answer it gets for any other id, 401, which is what makes a client renew
// a stale token. A browser's sign-in on a route only a bearer may call goes on unread, as the gate
// passes it, so the route refuses it as it does for any id.
func (s *server) refuseOwnerlessComment(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if s.browserOnABearerRoute(route, r) {
			handler(w, r)
			return
		}
		r, _, _, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		s.refuseIfOwnerless(w, r, handler)
	}
}

// browserOnABearerRoute reports whether r is a browser's sign-in on a route only a bearer may call,
// which both runs pass on unread for the route to refuse, as it does for any id.
func (s *server) browserOnABearerRoute(route apiRoute, r *http.Request) bool {
	presented, _ := s.credentialOf(r)
	return route.Auth == authBearer && presented == credentialSignIn
}

// refuseOwnerlessCommentAfterBody is the second run of the refusal, on a write: once the request's
// body is read and before the authority gates, the keyed layer and the handler. The later build
// copies each message into a comment with no issue and no document under the message's own id, so
// a caller that knows a message's id could start a write under it, which the first run passes as an
// id no comment holds, hold back its body until the copy commits, and then send it. This run
// refuses that request before the keyed layer, so no key keeps an answer. A message's id that no
// comment holds passes both runs and gets the answer of an id that no row holds, from the same
// layers, so neither run tells a caller whether a message exists.
//
// A route the decoder reads (apiRoute.decoded) runs it just inside the decoder, which has read the
// body and put it back. Every other route's body is read later, by the keyed layer or the handler,
// so readsBody has this run read it here, within the route's BodyLimit, and put it back as it came:
// a body past the bound is passed on whole, for the layer that refuses it to answer.
func (s *server) refuseOwnerlessCommentAfterBody(route apiRoute, readsBody bool, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" || route.Method == http.MethodGet {
		return handler
	}
	limit := route.BodyLimit.Bytes
	return func(w http.ResponseWriter, r *http.Request) {
		if s.browserOnABearerRoute(route, r) {
			handler(w, r)
			return
		}
		if readsBody && r.Body != nil {
			read, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
			rest := r.Body
			if err != nil {
				rest = io.NopCloser(errorReader{err})
			}
			r.Body = readCloser{io.MultiReader(bytes.NewReader(read), rest), r.Body}
		}
		s.refuseIfOwnerless(w, r, handler)
	}
}

// refuseIfOwnerless answers 403 THREAD_FORBIDDEN where the comment the path's {id} names has no
// issue and no document, and runs handler otherwise. An id that is no uuid and an id no comment
// holds go on to the route, which answers them as it does any other. Nothing moves a comment to
// another owner, so the owner this reads is the one the route reads. It reads public's table, so a
// read at a cut reads the present row, as the project check does.
func (s *server) refuseIfOwnerless(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) {
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		handler(w, r)
		return
	}
	var ownerless bool
	err := s.deps.Store.Pool.QueryRow(r.Context(),
		`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !ownerless:
		handler(w, r)
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("read the owner of comment %s: %w", id, err))
	default:
		writeError(w, r, apicode.ThreadForbidden, "comment "+id+" has no issue and no document, and no route of this server answers such a comment")
	}
}

// errorReader answers err to every read: the rest of a body whose read failed, so the layer that
// reads it next meets the failure the read met.
type errorReader struct{ err error }

func (reader errorReader) Read([]byte) (int, error) { return 0, reader.err }

type readCloser struct {
	io.Reader
	io.Closer
}
