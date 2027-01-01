package access

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type memberInput struct {
	MemberKind string `json:"member_kind" enum:"full,restricted" required:"true" description:"full: sees every public project and each private one whose list names them. restricted: sees only the projects whose lists name them; refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this release."`
}

const maxMemberPage = 100

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[core.PageQuery](r)
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	members, total, err := access.ListMembers(r.Context(), pool, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(members, total, query))
}

func (s *Server) putMember(w http.ResponseWriter, r *http.Request) {
	s.writeMember(w, r, func(_ context.Context, _ pgx.Tx, member model.Member) (any, error) { return member, nil })
}

func (s *Server) writeMember(w http.ResponseWriter, r *http.Request, answer func(context.Context, pgx.Tx, model.Member) (any, error)) {
	kind, err := access.ParseMemberKind(core.V2Body[memberInput](r).MemberKind)
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	if kind == model.MemberRestricted {
		core.WriteError(w, r, apicode.RestrictedMemberUnavailable, "making a person a restricted member is not yet available in this release")
		return
	}
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	member, err := access.SetMemberKind(ctx, tx, r.PathValue("email"), kind)
	var owns *access.MemberOwns
	switch {
	case errors.As(err, &owns):
		s.WriteMemberOwns(w, r, owns)
		return
	case errors.Is(err, access.ErrPrincipalInput), errors.Is(err, access.ErrMemberKindInput):
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	case errors.Is(err, access.ErrMemberNotFound):
		core.WriteError(w, r, apicode.MemberNotFound, err.Error())
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	written, err := answer(ctx, tx, member)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, written)
}

func (s *Server) WriteMemberOwns(w http.ResponseWriter, r *http.Request, owns *access.MemberOwns) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteError(w, r, apicode.MemberOwns, owns.Message(func(project string) bool {
		return viewer.Reads(project)
	}))
}
