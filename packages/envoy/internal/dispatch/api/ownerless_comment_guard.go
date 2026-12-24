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

func writesAComment(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "comment" && route.Method != http.MethodGet
}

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

func (s *server) ownerlessRefusalAfterBody(r *http.Request) error {
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	return s.ownerlessRefusal(ctx, r)
}

type commentBodyCheckKey struct{}

type commentBodyCheck struct {
	server  *server
	checked bool
}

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
