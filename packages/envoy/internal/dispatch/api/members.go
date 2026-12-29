package api

import (
	"encoding/json"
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

const adminRequiredText = "only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members"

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
	mutation := goingMutation(ctx)
	if err := mutation.prepareIssueWrite(ctx, tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var held map[string]json.RawMessage
	if mutation != nil {
		var was string
		if err := tx.QueryRow(ctx, `select member_kind from people where email = $1`,
			model.CanonicalLogin(r.PathValue("email"))).Scan(&was); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		held = goingMemberValues(was)
	}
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
	if mutation != nil {
		if err := mutation.keepSetting(ctx, tx, model.CanonicalLogin(r.PathValue("email")), "", held,
			goingMemberValues(member.MemberKind), http.StatusOK); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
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
