package api

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type cursorPageQuery struct {
	Limit int    `query:"limit"`
	After string `query:"after"`
}

// pageLimit reads the optional page size, defaulting to the route's maximum.
func pageLimit(query url.Values, max int) (int, error) {
	value, present, valid := parseQueryInt(query, "limit", 1, max)
	if !present {
		return max, nil
	}
	if !valid {
		return 0, errorf(http.StatusBadRequest, "INVALID_QUERY", "limit must be one integer from 1 to %d", max)
	}
	return value, nil
}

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
		s.writeAuthenticationError(w, err)
		return false
	}
	if !s.isAdmin(actor) {
		writeError(w, "ADMIN_REQUIRED", http.StatusForbidden, "only a Dispatch administrator can manage members")
		return false
	}
	return true
}

// listMembers answers one page in email order, with an email cursor when more members follow.
func (s *server) listMembers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	query := r.URL.Query()
	limit, err := pageLimit(query, maxMemberPage)
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	var after string
	if values, present := query["after"]; present {
		after = query.Get("after")
		if len(values) != 1 || after == "" || !utf8.ValidString(after) || strings.ContainsRune(after, 0) {
			writeError(w, "INVALID_QUERY", http.StatusBadRequest, "after must be one email address")
			return
		}
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	if after != "" {
		if email, err := access.PersonPrincipal(after); err == nil {
			after = email
		} else {
			// Older deployments recorded logins that are not emails. Their pages still emit a
			// cursor for those rows, so accept such a cursor only while the row exists.
			kind, err := access.MemberKind(r.Context(), pool, after)
			if err != nil {
				s.writeHandlerError(w, err)
				return
			}
			if kind == model.MemberNone {
				writeError(w, "INVALID_QUERY", http.StatusBadRequest, "after must be an email address or a cursor from the previous page")
				return
			}
			after = model.CanonicalLogin(after)
		}
	}
	page, err := access.ListMembers(r.Context(), pool, after, limit)
	if err != nil {
		s.writeHandlerError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

// putMember registers a person or changes their kind, even on projects the admin cannot see.
func (s *server) putMember(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var input memberInput
	if err := decodeJSON(r, &input); err != nil {
		var refusal *apiError
		if errors.As(err, &refusal) && refusal.status == http.StatusBadRequest {
			writeError(w, "MEMBER_INPUT", http.StatusBadRequest, refusal.message)
		} else {
			s.writeHandlerError(w, err)
		}
		return
	}
	kind, err := access.ParseMemberKind(input.MemberKind)
	if err != nil {
		writeError(w, "MEMBER_INPUT", http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, err)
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
		writeError(w, "MEMBER_INPUT", http.StatusBadRequest, err.Error())
		return
	}
	var owned *access.MemberOwns
	if errors.As(err, &owned) {
		viewer, ok := store.ViewerFrom(ctx)
		writeError(w, "MEMBER_OWNS", http.StatusConflict, owned.Message(func(key string) bool {
			return ok && (viewer.All || slices.Contains(viewer.Sees, key))
		}, viewer.Open))
		return
	}
	if err != nil {
		s.writeAccessError(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, member)
}
