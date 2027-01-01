package access

import (
	"errors"
	"net/http"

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
	routing.WriteJSON(w, http.StatusOK, member)
}

// deleteMember removes an admin's registration of the email (access.RemoveRegistration), for an
// outsider (Deps.Outsider) or a colleague. Once the removal commits, it drops what this process's
// identity cache holds of each token it revoked and of the person's sign-in; another process refuses
// them once its own entries end.
func (s *Server) deleteMember(w http.ResponseWriter, r *http.Request) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	outsider := s.Deps.Outsider != nil && s.Deps.Outsider(email)
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	removal, err := access.RemoveRegistration(ctx, tx, email, outsider, actor.ID)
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
	err = tx.Commit(ctx)
	if removal.LoginsEnded {
		// A commit that failed may have landed all the same, and a drop costs only a read.
		for _, id := range removal.RevokedTokens {
			s.Deps.IdentityCache.ForgetToken(id)
		}
		s.Deps.IdentityCache.ForgetLogin(removal.Member.Email)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := memberRemoval{Email: removal.Member.Email, LoginsEnded: removal.LoginsEnded}
	if removal.Member.MemberKind != string(model.MemberNone) {
		answer.MemberKind = &removal.Member.MemberKind
	}
	core.WriteJSON(w, http.StatusOK, answer)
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
