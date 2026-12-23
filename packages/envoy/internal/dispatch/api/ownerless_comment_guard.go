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
		if refusal := s.ownerlessRefusal(r); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

// A write can wait on its body while the later release copies a message into comments under the
// message's id. Recheck after that wait, but do not read a body the route would ignore or refuse
// before reading: its consumer retains the body limit, Expect handling and read-error policy.
// Decoded routes have already read their body here. Other routes defer to the JSON reader or
// keyed layer, before either uses the body to write or claim a key.
func (s *server) refuseOwnerlessCommentAfterBody(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" || route.Method == http.MethodGet {
		return handler
	}
	decoded := route.decoded()
	return func(w http.ResponseWriter, r *http.Request) {
		if s.browserOnABearerRoute(route, r) {
			handler(w, r)
			return
		}
		if decoded {
			if err := s.ownerlessRefusal(r); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		} else {
			r = r.WithContext(context.WithValue(r.Context(), commentBodyCheckKey{}, &commentBodyCheck{server: s}))
		}
		handler(w, r)
	}
}

// ownerlessRefusal is the refusal of the comment r's {id} names where it has no issue and no
// document, 403 THREAD_FORBIDDEN, and nil for an id that is no uuid, an id no comment holds and a
// comment of an issue or a document, which the route answers as it does any other. Nothing moves a
// comment to another owner, so the owner this reads is the one the route reads. It reads public's
// table, so a read at a cut reads the present row, as the project check does.
func (s *server) ownerlessRefusal(r *http.Request) error {
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		return nil
	}
	var ownerless bool
	err := s.deps.Store.Pool.QueryRow(r.Context(),
		`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !ownerless:
		return nil
	case err != nil:
		return fmt.Errorf("read the owner of comment %s: %w", id, err)
	}
	return errorf(apicode.ThreadForbidden, "comment %s has no issue and no document, and no route of this server answers such a comment", id)
}

type commentBodyCheckKey struct{}

type commentBodyCheck struct {
	server  *server
	checked bool
}

// A keyed write checks before claiming its key, then decodes the saved bytes in its handler.
// That second read must not introduce a refusal whose answer the key would keep.
func checkCommentAfterBody(r *http.Request) error {
	check, _ := r.Context().Value(commentBodyCheckKey{}).(*commentBodyCheck)
	if check == nil || check.checked {
		return nil
	}
	if err := check.server.ownerlessRefusal(r); err != nil {
		return err
	}
	check.checked = true
	return nil
}
