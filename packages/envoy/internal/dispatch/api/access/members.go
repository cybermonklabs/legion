package access

import (
	"errors"
	"net/http"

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
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, member)
}

// deleteMember removes an admin's registration of the email (access.RemoveRegistration). The kind
// it leaves is the one a sign-in gives with no registration (Deps.UnregisteredRestricted). A removal
// that would leave a restricted member is refused before any lock while restricted members are
// unavailable (Deps.RestrictedRemovalAvailable), as putMember refuses a restricted write: the read
// of whether the row stays takes no lock, and the removal reads it again under its locks.
func (s *Server) deleteMember(w http.ResponseWriter, r *http.Request) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	kind := model.MemberFull
	if s.Deps.UnregisteredRestricted != nil && s.Deps.UnregisteredRestricted(email) {
		kind = model.MemberRestricted
	}
	ctx := r.Context()
	if kind == model.MemberRestricted && !s.Deps.RestrictedRemovalAvailable {
		pool, err := s.ReadyPool()
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		stays, err := access.RegistrationKeepsItsMember(ctx, pool, email)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if stays {
			core.WriteError(w, r, apicode.RestrictedMemberUnavailable, "a removal that leaves a restricted member is not yet available in this release")
			return
		}
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	member, err := access.RemoveRegistration(ctx, tx, email, kind)
	var owns *access.MemberOwns
	switch {
	case errors.As(err, &owns):
		s.WriteMemberOwns(w, r, owns)
		return
	case errors.Is(err, access.ErrPrincipalInput):
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	case errors.Is(err, access.ErrMemberNotRegistered):
		core.WriteError(w, r, apicode.MemberNotFound, err.Error())
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	if member.MemberKind == string(model.MemberRestricted) && !s.Deps.RestrictedRemovalAvailable {
		// The person signed in between the unlocked read and the removal's locks.
		core.WriteError(w, r, apicode.RestrictedMemberUnavailable, "a removal that leaves a restricted member is not yet available in this release")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	removal := memberRemoval{Email: member.Email}
	if member.MemberKind != string(model.MemberNone) {
		removal.MemberKind = &member.MemberKind
	}
	core.WriteJSON(w, http.StatusOK, removal)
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
