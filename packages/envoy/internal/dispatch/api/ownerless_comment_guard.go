package api

import (
	"context"
	"errors"
	"fmt"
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
		if refusal := s.ownerlessRefusal(r.Context(), r); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

// refuseOwnerlessCommentAfterDecoder is the second run of the refusal of a comment with no issue
// and no document, on a write of a route the /api/v2 decoder reads: once the decoder has read the
// body, it answers 403 THREAD_FORBIDDEN where the comment {id} names has no issue and no document.
// A write can wait on its body while the later release copies a message into comments under the
// message's id, so the first run's answer can be stale by then. A browser's sign-in on a route
// only a bearer may call goes on unchecked, as the first run lets it, and the route refuses it as
// it does for any id.
func (s *server) refuseOwnerlessCommentAfterDecoder(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.browserOnABearerRoute(route, r) {
			if err := s.ownerlessRefusalAfterBody(r); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		handler(w, r)
	}
}

// checkOwnerlessCommentAtBodyRead marks a write of a route no decoder reads for the second run of
// the refusal, which runs where the route's own consumer holds the whole body
// (checkCommentAfterBody): the JSON reader or the keyed layer. It reads no body itself, so the
// consumer answers the body's limit, Expect: 100-continue and a failed read; a consumer that reads
// no body, such as followerActor for a browser's sign-in, runs no second check. A browser's
// sign-in on a route only a bearer may call is left unmarked, as the first run lets it go on.
func (s *server) checkOwnerlessCommentAtBodyRead(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.browserOnABearerRoute(route, r) {
			r = r.WithContext(context.WithValue(r.Context(), commentBodyCheckKey{}, &commentBodyCheck{server: s}))
		}
		handler(w, r)
	}
}

// writesAComment reports whether route is a write whose {id} names a comment.
func writesAComment(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "comment" && route.Method != http.MethodGet
}

// ownerlessRefusal is the refusal of the comment r's {id} names where it has no issue and no
// document, 403 THREAD_FORBIDDEN, and nil for an id that is no uuid, an id no comment holds and a
// comment of an issue or a document, which the route answers as it does any other. Nothing moves a
// comment to another owner, so the owner this reads is the one the route reads. It reads public's
// table, so a read at a cut reads the present row, as the project check does.
func (s *server) ownerlessRefusal(ctx context.Context, r *http.Request) error {
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		return nil
	}
	var ownerless bool
	err := s.deps.Store.Pool.QueryRow(ctx,
		`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !ownerless:
		return nil
	case err != nil:
		return fmt.Errorf("read the owner of comment %s: %w", id, err)
	}
	return errorf(apicode.ThreadForbidden, "comment %s has no issue and no document, and no route of this server answers such a comment", id)
}

// ownerlessRefusalAfterBody is ownerlessRefusal once the request's whole body has arrived. A client
// can close its side then, which cancels r's context, and the keyed layer runs its write on past
// that; so this read runs whatever the client does, bounded by keyedBookkeeping, as the layer's
// claim does.
func (s *server) ownerlessRefusalAfterBody(r *http.Request) error {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	return s.ownerlessRefusal(ctx, r)
}

type commentBodyCheckKey struct{}

// commentBodyCheck is the mark checkOwnerlessCommentAtBodyRead puts on a write, and whether its
// check has run.
type commentBodyCheck struct {
	server  *server
	checked bool
}

// checkCommentAfterBody runs the second run of the refusal on a write that
// checkOwnerlessCommentAtBodyRead marked, and answers the refusal or nil; on any other request it
// answers nil. A body's consumer calls it once it holds the body and before it uses it: the JSON
// reader once it has decoded the body's one value, the keyed layer after its spool and before it
// claims the key, and the key-alone path after its digest. It runs once per request, since the
// keyed layer's handler decodes the saved bytes again and that second read must not meet a refusal
// whose answer the key would keep.
func checkCommentAfterBody(r *http.Request) error {
	check, _ := r.Context().Value(commentBodyCheckKey{}).(*commentBodyCheck)
	if check == nil || check.checked {
		return nil
	}
	if err := check.server.ownerlessRefusalAfterBody(r); err != nil {
		return err
	}
	check.checked = true
	return nil
}
