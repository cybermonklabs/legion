package api

// members.go is the deployment's members, which its administrators (DISPATCH_ADMINS) alone read
// and change: GET /members, every person Dispatch holds with their member kind, and PUT
// /members/{email}, a person made a full or a restricted member, each a row served at /api/v1 and
// /api/v2. A restricted member sees only the projects whose lists name them; a person's first
// sign-in makes their row, and a full member is restricted only by an administrator here.

import (
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type memberInput struct {
	MemberKind string `json:"member_kind" enum:"full,restricted" required:"true"`
}

// maxMemberPage is the most members one page of GET /members holds, and the page a request that
// names no limit reads.
const maxMemberPage = 100

// requireAdmin is the person r acts for (actingPerson) where they act as an administrator over
// the members (adminReaches with no project: only their own sign-in does), and false, with the
// refusal written, where they do not: 403 ADMIN_REQUIRED.
func (s *server) requireAdmin(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	by, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if !s.adminReaches(r, viewer, "") {
		writeError(w, r, apicode.AdminRequired,
			"only an administrator of this Dispatch (DISPATCH_ADMINS), signed in as themselves rather than through an agent's credential, reads and changes its members")
		return model.Actor{}, false
	}
	return by, true
}

// listMembers answers GET /members: one page of the people Dispatch holds, in email order.
func (s *server) listMembers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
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

// putMember answers PUT /members/{email}: the person made the kind the body names
// (access.SetMemberKind), whatever projects the administrator sees, and the person as the write left
// them. A person who owns a project or a group is not made restricted: 409 MEMBER_OWNS names each
// project the administrator sees and counts the others (writeMemberOwns).
func (s *server) putMember(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	kind, err := access.ParseMemberKind(v2Body[memberInput](r).MemberKind)
	if err != nil {
		writeError(w, r, apicode.MemberInput, err.Error())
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

// writeMemberOwns answers 409 MEMBER_OWNS for owns, its message naming each project the
// administrator's viewer sees and counting the rest, so the refusal names no project they may not
// see.
func (s *server) writeMemberOwns(w http.ResponseWriter, r *http.Request, owns *access.MemberOwns) {
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writeError(w, r, apicode.MemberOwns, owns.Message(func(project string) bool {
		return viewer.All || slices.Contains(viewer.Sees, project)
	}))
}
