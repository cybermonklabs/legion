package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type memberInput struct {
	MemberKind string `json:"member_kind" enum:"full,restricted" required:"true" description:"full: sees every public project and each private one whose list names them. restricted: sees only the projects whose lists name them; refused 409 RESTRICTED_MEMBER_UNAVAILABLE in this release."`
}

const maxMemberPage = 100

// adminRequiredText is the words of the members' caller rules' refusal (callerAdmin).
const adminRequiredText = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"

// refusesAllButAnAdmin is the late test of callerAdmin and callerAdminApprove: it refuses every
// caller but an administrator over the members (adminReaches with no project: only their own
// sign-in is one), on the viewer the sight gate read for the caller, and fails closed on a request
// that carries none.
func refusesAllButAnAdmin(s *server, r *http.Request, _ model.Actor, _ bool) bool {
	viewer, read := viewerFrom(r.Context())
	return !read || !s.adminReaches(r, viewer, "")
}

func (s *server) listMembers(w http.ResponseWriter, r *http.Request) {
	query := v2Query[pageQuery](r)
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	members, total, err := access.ListMembers(r.Context(), pool, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(members, total, query))
}

func (s *server) putMember(w http.ResponseWriter, r *http.Request) {
	kind, err := access.ParseMemberKind(v2Body[memberInput](r).MemberKind)
	if err != nil {
		writeError(w, r, apicode.MemberInput, err.Error())
		return
	}
	if kind == model.MemberRestricted {
		writeError(w, r, apicode.RestrictedMemberUnavailable, "making a person a restricted member is not yet available in this release")
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	member, err := access.SetMemberKind(ctx, tx, r.PathValue("email"), kind)
	var owns *access.MemberOwns
	switch {
	case errors.As(err, &owns):
		s.writeMemberOwns(w, r, owns)
		return
	case errors.Is(err, access.ErrPrincipalInput), errors.Is(err, access.ErrMemberKindInput):
		writeError(w, r, apicode.MemberInput, err.Error())
		return
	case errors.Is(err, access.ErrMemberNotFound):
		writeError(w, r, apicode.MemberNotFound, err.Error())
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, member)
}

func (s *server) writeMemberOwns(w http.ResponseWriter, r *http.Request, owns *access.MemberOwns) {
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writeError(w, r, apicode.MemberOwns, owns.Message(func(project string) bool {
		return viewerReads(viewer, project)
	}))
}
