package core

import (
	"context"

	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func (*Server) OwnerlessRefusal(ctx context.Context, q Queryer, requested string) error {
	id, ok := access.CanonicalID(requested)
	if !ok {
		return nil
	}
	var ownerless bool
	err := q.QueryRow(ctx,
		`select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`, id).Scan(&ownerless)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !ownerless:
		return nil
	case err != nil:
		return fmt.Errorf("read the owner of comment %s: %w", id, err)
	}
	return OwnerlessCommentRefusal(id)
}

func (s *Server) WriteMissingMessage(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrLaterPost) {
		w.Header().Set("Connection", "close")
	}
	s.WriteHandlerError(w, r, err)
}

func (s *Server) OwnerlessRefusalAfterBody(r *http.Request, requested string) error {
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), KeyedBookkeeping)
	defer cancel()
	return s.OwnerlessRefusal(ctx, s.Database(), requested)
}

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
