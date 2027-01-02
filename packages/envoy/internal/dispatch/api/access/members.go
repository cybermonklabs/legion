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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	routing.WriteJSON(w, http.StatusOK, core.NewPage(members, total, query))
}

func (s *Server) putMember(w http.ResponseWriter, r *http.Request) {
	kind, err := access.ParseMemberKind(core.V2Body[memberInput](r).MemberKind)
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	var written model.Member
	err = s.changeMember(r.Context(), r.PathValue("email"), kind, func(_ pgx.Tx, member model.Member) error {
		written = member
		return nil
	})
	if owns, ok := errors.AsType[*access.MemberOwns](err); ok {
		s.WriteMemberOwns(w, r, owns)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, written)
}

// changeMember makes the person email a member of kind. answer reads the answer in the same transaction. The caller
// turns an *access.MemberOwns into its refusal, because that names only the projects that the viewer reads.
func (s *Server) changeMember(ctx context.Context, email string, kind model.MemberKind, answer func(pgx.Tx, model.Member) error) error {
	if kind == model.MemberRestricted {
		return core.Errorf(apicode.RestrictedMemberUnavailable, "making a person a restricted member is not yet available in this release")
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	member, err := access.SetMemberKind(ctx, tx, email, kind)
	switch {
	case errors.Is(err, access.ErrPrincipalInput), errors.Is(err, access.ErrMemberKindInput):
		return core.Errorf(apicode.MemberInput, "%s", err)
	case errors.Is(err, access.ErrMemberNotFound):
		return core.Errorf(apicode.MemberNotFound, "%s", err)
	case err != nil:
		return err
	}
	if err := answer(tx, member); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) WriteMemberOwns(w http.ResponseWriter, r *http.Request, owns *access.MemberOwns) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteHandlerError(w, r, refusedMemberOwns(viewer, owns))
}
