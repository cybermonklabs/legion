package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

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
// login, sign-in, session and project checks, which answer such a write first; outside the
// delegated-write gate, the run check, the body's decoder, the authority gates, the keyed layer and
// the handler, so it reads no body and looks up no key. An id that is no uuid and a comment no row
// holds pass on to the route, which answers them as it does any other.
// Nothing moves a comment to another owner, so the owner this reads is the one the route reads. It
// reads public's table, so a read at a cut reads the present row, as the project check does.
func (s *server) refuseOwnerlessComment(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := postgresUUID(r.PathValue("id"))
		if !ok {
			handler(w, r)
			return
		}
		var ownerless bool
		err := s.deps.Store.Pool.QueryRow(r.Context(),
			`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			s.writeHandlerError(w, r, fmt.Errorf("read the owner of comment %s: %w", id, err))
			return
		case ownerless:
			writeError(w, r, apicode.ThreadForbidden, "comment "+id+" has no issue and no document, and no route of this server answers such a comment")
			return
		}
		handler(w, r)
	}
}
