package core

import (
	"context"

	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) OwnerlessRefusal(ctx context.Context, requested string) error {
	id, ok := PostgresUUID(requested)
	if !ok {
		return nil
	}
	var ownerless bool
	err := s.Deps.Store.Pool.QueryRow(ctx,
		`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !ownerless:
		return nil
	case err != nil:
		return fmt.Errorf("read the owner of comment %s: %w", id, err)
	}
	return OwnerlessCommentRefusal(id)
}

func OwnerlessCommentRefusal(id string) error {
	return Errorf(apicode.ThreadForbidden, "comment %s has no issue and no document, and no route of this server answers such a comment", id)
}

func (s *Server) RefuseMissingMessage(w http.ResponseWriter, r *http.Request, q Queryer, missing error) {
	later, err := namesLaterPost(r.Context(), q, r.PathValue("id"))
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case later:
		s.SendOnToTheLaterBuild(w, r)
	default:
		s.WriteHandlerError(w, r, missing)
	}
}

func (s *Server) SendOnToTheLaterBuild(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Connection", "close")
	s.WriteHandlerError(w, r, Errorf(apicode.RecoveryUnreadable,
		"this server does not read this post: send the request again, and a server that reads it can answer"))
}

func namesLaterPost(ctx context.Context, q Queryer, requested string) (bool, error) {
	id, ok := PostgresUUID(requested)
	if !ok {
		return false, nil
	}
	var later bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from public.comments c where c.id = $1 and `+model.OwnerlessCommentSQL("c")+`)
		   and not exists (select 1 from public.messages m where m.id = $1)
	`, id).Scan(&later); err != nil {
		return false, fmt.Errorf("read whether %s is a post of a later build: %w", id, err)
	}
	return later, nil
}

func (s *Server) OwnerlessRefusalAfterBody(r *http.Request, requested string) error {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), KeyedBookkeeping)
	defer cancel()
	return s.OwnerlessRefusal(ctx, requested)
}

type CommentBodyCheckKey struct{}

type CommentBodyCheck struct {
	Server  *Server `json:"-" dispatch:"private"`
	Id      string  `json:"-" dispatch:"private"`
	checked bool
}

func CheckCommentAfterBody(r *http.Request) error {
	check, _ := r.Context().Value(CommentBodyCheckKey{}).(*CommentBodyCheck)
	if check == nil || check.checked {
		return nil
	}
	if err := check.Server.OwnerlessRefusalAfterBody(r, check.Id); err != nil {
		return err
	}
	check.checked = true
	return nil
}

type HeldRefusal struct {
	refusal string
}

// HoldRefusal keeps the refusal's name until the buffered answer is sent to the request's log.
func (a *HeldRefusal) HoldRefusal(name string) { a.refusal = name }

func (a *HeldRefusal) NoteRefusal(w http.ResponseWriter) {
	if a.refusal != "" {
		accesslog.NoteRefusal(w, a.refusal)
	}
}
