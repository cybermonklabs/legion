package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type memberInput struct {
	MemberKind string `json:"member_kind" enum:"full,limited" required:"true"`
}

const maxMemberPage = 100

// isAdmin reports whether the actor acts for a person on the deployment's admin list.
func (s *server) isAdmin(actor model.Actor) bool {
	login, acts := actorPerson(actor)
	return acts && slices.Contains(s.deps.Admins, login)
}

// requireAdmin checks the admin list after the route has checked the credential's scopes.
func (s *server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !s.isAdmin(actor) {
		writeError(w, r, apicode.AdminRequired, "only a Dispatch administrator can manage members")
		return false
	}
	return true
}

// listMembers answers one page in email order.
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

// putMember registers a person or changes their kind, even on projects the admin cannot see.
func (s *server) putMember(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	input := v2Body[memberInput](r)
	kind, err := access.ParseMemberKind(input.MemberKind)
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
	var member model.Member
	err = store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		var err error
		member, _, err = access.SetMemberKind(ctx, tx, r.PathValue("email"), kind)
		return err
	})
	if errors.Is(err, access.ErrPrincipalInput) {
		writeError(w, r, apicode.MemberInput, err.Error())
		return
	}
	var owned *access.MemberOwns
	if errors.As(err, &owned) {
		writeMemberOwns(w, r, owned)
		return
	}
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, member)
}

type memberOwnsBody struct {
	Code     string   `json:"code"`
	Error    string   `json:"error"`
	Projects []string `json:"projects"`
	Groups   []string `json:"groups"`
}

// writeMemberOwns names only the projects and groups the caller may see.
func writeMemberOwns(w http.ResponseWriter, r *http.Request, owned *access.MemberOwns) {
	viewer, ok := store.ViewerFrom(r.Context())
	sees := func(key string) bool {
		return ok && (viewer.All || slices.Contains(viewer.Sees, key))
	}
	code, status := refusalPair(r, apicode.MemberOwns)
	body := memberOwnsBody{
		Code: code, Error: owned.Message(sees, viewer.Open),
		Projects: []string{}, Groups: []string{},
	}
	for _, key := range owned.Projects {
		if sees(key) {
			body.Projects = append(body.Projects, key)
		}
	}
	if viewer.Open && len(owned.Groups) > 0 {
		body.Groups = owned.Groups
	}
	WriteJSON(w, status, body)
}
