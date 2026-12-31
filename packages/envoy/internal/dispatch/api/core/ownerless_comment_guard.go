package core

import (
	"context"

	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func OwnerlessCommentRefusal(id string) error {
	return Errorf(apicode.ThreadForbidden, "comment %s has no issue and no document, and no route of this server answers such a comment", id)
}

var ErrLaterPost = Errorf(apicode.RecoveryUnreadable,
	"this server does not read this post: send the request again, and a server that reads it can answer")

func MissingMessageRefusal(ctx context.Context, q Queryer, id string, missing error) (refusal, err error) {
	later, err := namesLaterPost(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if later {
		return ErrLaterPost, nil
	}
	return missing, nil
}

func (s *Server) RefuseMissingMessage(w http.ResponseWriter, r *http.Request, q Queryer, missing error) {
	refusal, err := MissingMessageRefusal(r.Context(), q, r.PathValue("id"), missing)
	if err == nil {
		err = refusal
	}
	s.WriteMissingMessage(w, r, err)
}

func (s *Server) WriteMissingMessage(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrLaterPost) {
		w.Header().Set("Connection", "close")
	}
	s.WriteHandlerError(w, r, err)
}

func namesLaterPost(ctx context.Context, q Queryer, requested string) (bool, error) {
	id, ok := access.CanonicalID(requested)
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
	return s.OwnerlessRefusal(ctx, s.Database(), requested)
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
	refusal    string
	code       apicode.Code
	callStatus int
}

// HoldRefusal keeps the refusal's name until the buffered answer is sent to the request's log.
func (a *HeldRefusal) HoldRefusal(name string) { a.refusal = name }

// RecordRefusalCode keeps the refusal's code and call status beside its name until the buffered
// answer is sent, so the writer the answer is sent to records them as it would an unbuffered one.
func (a *HeldRefusal) RecordRefusalCode(code apicode.Code, callStatus int) {
	a.code, a.callStatus = code, callStatus
}

func (a *HeldRefusal) NoteRefusal(w http.ResponseWriter) {
	if a.refusal != "" {
		accesslog.NoteRefusal(w, a.refusal)
	}
	if !a.code.IsZero() {
		apirefusal.RecordCode(w, a.code, a.callStatus)
	}
}
