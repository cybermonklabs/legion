package api

import (
	"cmp"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// refuseOwnerlessComment is the layer of every route whose {id} names a comment (an idRoute of kind
// comment), each method, read and write: where that comment has no issue and no document, it answers
// 403 THREAD_FORBIDDEN and nothing of the route runs.
//
// No write of this build makes such a comment, but a later build writes a post to one session as a
// comment that has neither, into the database this build serves beside it while that build rolls out
// and after a rollback to this one. This build holds no rule of who reads such a post, and a route of
// a comment answers the comment whole, a write's answer among them (a state put that changes nothing
// reads it under no lock), so it answers none of them, as a direct message's read refuses a session
// outside its conversation (readableThreadAs).
//
// It runs inside the prefix layer, so it reads the comment a short id names, and inside a write's
// login, sign-in and session checks; just outside the sight gate, which once a project is private
// answers every caller but the server its 404 for such a comment, read by a client as a deleted post
// where the later build answers 200; and outside the project check, the delegated-write gate, the
// run check, the body's decoder, the authority gates, the keyed layer and the handler, so it reads
// no body and looks up no key. It reads the caller first, as the sight gate does (requestViewerOf),
// which then reuses that read: a credential that does not resolve gets the answer it gets for any
// other id, 401, which is what makes a client renew a stale token. A project-scoped credential's
// write, which the sight gate leaves to the project check (leftToTheProjectCheck), goes on: that
// check refuses a write of a row that belongs to no project and of an id no row holds, so it
// answers such a write PROJECT_SCOPE.
//
// An id that is no uuid and an id no comment holds go on to the route, which answers them as it
// does any other, but for an id a message holds: the later build copies each message into a comment
// under the message's own id, so that comment can commit between this read and the route's, while a
// write waits on its body. Such an id gets the route's own missing-comment answer at once
// (idRoute.NotFound), the answer the route gives it while no copy exists. A browser's sign-in on a
// route only a bearer may call goes on unread, as the sight gate passes it, so the route refuses it
// as it does for any id. Nothing moves a comment to another owner, so the owner this reads is the
// one the route reads. It reads public's tables, so a read at a cut reads the present rows, as the
// project check does.
func (s *server) refuseOwnerlessComment(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	everyCaller, bearerOnly := holdsEveryCaller(route), route.Auth == authBearer
	return func(w http.ResponseWriter, r *http.Request) {
		if presented, _ := s.credentialOf(r); bearerOnly && presented == credentialSignIn {
			handler(w, r)
			return
		}
		r, _, _, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if !everyCaller {
			var left bool
			if r, _, left = s.leftToTheProjectCheck(r); left {
				handler(w, r)
				return
			}
		}
		id, ok := postgresUUID(r.PathValue("id"))
		if !ok {
			handler(w, r)
			return
		}
		var ownerless *bool
		var message bool
		err = s.deps.Store.Pool.QueryRow(r.Context(), `select
			(select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			exists (select 1 from public.messages m where m.id = $1)`, id).Scan(&ownerless, &message)
		switch {
		case err != nil:
			s.writeHandlerError(w, r, fmt.Errorf("read the owner of comment %s: %w", id, err))
		case ownerless != nil && *ownerless:
			writeError(w, r, apicode.ThreadForbidden, "comment "+id+" has no issue and no document, and no route of this server answers such a comment")
		case ownerless == nil && message:
			writeError(w, r, route.IDs.NotFound, cmp.Or(route.IDs.NotFoundMessage, "no comment has the id "+id))
		default:
			handler(w, r)
		}
	}
}
