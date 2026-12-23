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

func (s *server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := s.actingPerson(w, r); !ok {
		return false
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !s.adminReaches(r, viewer, "") {
		writeError(w, r, apicode.AdminRequired,
			"only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members")
		return false
	}
	return true
}

func (s *server) listMembers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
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
	if !s.requireAdmin(w, r) {
		return
	}
	kind, err := access.ParseMemberKind(v2Body[memberInput](r).MemberKind)
	if err != nil {
		writeError(w, r, apicode.MemberInput, err.Error())
		return
	}
	if kind == model.MemberRestricted {
		writeError(w, r, apicode.RestrictedMemberUnavailable, "making a person a restricted member is not yet available in this release")
		return
	}
	// The refusal that names projects reads the caller's viewer (writeMemberOwns) before the
	// transaction opens: resolving a bearer caller can reach the token broker over HTTP, which no
	// write transaction may wait on.
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		writeMemberOwns(w, r, viewer, owns)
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

func writeMemberOwns(w http.ResponseWriter, r *http.Request, viewer model.Viewer, owns *access.MemberOwns) {
	writeError(w, r, apicode.MemberOwns, owns.Message(func(project string) bool {
		return viewerReads(viewer, project)
	}))
}
