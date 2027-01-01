package access

import (
	"errors"
	"net/http"
	"strings"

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
	if member, ok := s.setMemberKind(w, r, core.V2Body[memberInput](r).MemberKind); ok {
		core.WriteJSON(w, http.StatusOK, member)
	}
}

// patchPerson registers the person {email} as the member_kind its body names, as putMember does, or
// removes their registration (removeRegistration) where member_kind is null. A body that names no
// member_kind changes nothing.
func (s *Server) patchPerson(w http.ResponseWriter, r *http.Request) {
	if kind := core.V2Body[personPatchInput](r).MemberKind; kind != nil {
		if member, ok := s.setMemberKind(w, r, *kind); ok {
			core.WriteJSON(w, http.StatusOK, personRegistration{Email: member.Email, MemberKind: &member.MemberKind})
		}
		return
	}
	if !sendsMember(r, "member_kind") {
		core.WriteError(w, r, apicode.MemberInput, "member_kind is required: full, restricted, or null to remove the registration")
		return
	}
	if answer, ok := s.removeRegistration(w, r); ok {
		core.WriteJSON(w, http.StatusOK, answer)
	}
}

// sendsMember reports whether the request's JSON body names the member, null or not, as the decoder
// matches a member to a field: whatever the case of its letters.
func sendsMember(r *http.Request, name string) bool {
	decoded, _ := core.DecodedV2(r)
	for member := range decoded.Members {
		if strings.EqualFold(member, name) {
			return true
		}
	}
	return false
}

// setMemberKind registers the person {email} as the kind sent (access.SetMemberKind) and answers the
// member as the write left them; it writes the refusal and answers false when the write did not commit.
func (s *Server) setMemberKind(w http.ResponseWriter, r *http.Request, sent string) (model.Member, bool) {
	kind, err := access.ParseMemberKind(sent)
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return model.Member{}, false
	}
	if kind == model.MemberRestricted {
		core.WriteError(w, r, apicode.RestrictedMemberUnavailable, "making a person a restricted member is not yet available in this release")
		return model.Member{}, false
	}
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Member{}, false
	}
	defer tx.Rollback(ctx)
	member, err := access.SetMemberKind(ctx, tx, r.PathValue("email"), kind)
	var owns *access.MemberOwns
	switch {
	case errors.As(err, &owns):
		s.WriteMemberOwns(w, r, owns)
		return model.Member{}, false
	case errors.Is(err, access.ErrPrincipalInput), errors.Is(err, access.ErrMemberKindInput):
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return model.Member{}, false
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return model.Member{}, false
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Member{}, false
	}
	return member, true
}

// removeRegistration removes an admin's registration of the person {email} (access.RemoveRegistration),
// for an outsider (Deps.Outsider) or a colleague, and answers the person as the removal left them; it
// writes the refusal and answers false when the removal did not commit. Once the removal commits, it
// drops what this process's identity cache holds of each token it revoked and of the person's sign-in;
// another process refuses them once its own entries end.
func (s *Server) removeRegistration(w http.ResponseWriter, r *http.Request) (personRegistration, bool) {
	email, err := access.PersonPrincipal(r.PathValue("email"))
	if err != nil {
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return personRegistration{}, false
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return personRegistration{}, false
	}
	outsider := s.Deps.Outsider != nil && s.Deps.Outsider(email)
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return personRegistration{}, false
	}
	defer tx.Rollback(ctx)
	removal, err := access.RemoveRegistration(ctx, tx, email, outsider, actor.ID)
	var owns *access.MemberOwns
	switch {
	case errors.As(err, &owns):
		s.WriteMemberOwns(w, r, owns)
		return personRegistration{}, false
	case errors.Is(err, access.ErrPrincipalInput):
		core.WriteError(w, r, apicode.MemberInput, err.Error())
		return personRegistration{}, false
	case errors.Is(err, access.ErrMemberNotRegistered):
		core.WriteError(w, r, apicode.MemberNotFound, err.Error())
		return personRegistration{}, false
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return personRegistration{}, false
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
		return personRegistration{}, false
	}
	answer := personRegistration{Email: removal.Member.Email, LoginsEnded: removal.LoginsEnded}
	if removal.Member.MemberKind != string(model.MemberNone) {
		answer.MemberKind = &removal.Member.MemberKind
	}
	return answer, true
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
