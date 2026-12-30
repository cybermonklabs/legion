package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func canonicalizeUUIDPath(r *http.Request, name string) {
	value := r.PathValue(name)
	parsed, err := uuid.Parse(value)
	if err != nil {
		return
	}
	if canonical := parsed.String(); canonical != value {
		r.SetPathValue(name, canonical)
	}
}

func (s *server) resolveIDPrefixes(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil {
		return handler
	}
	entry := *route.IDs
	return func(w http.ResponseWriter, r *http.Request) {
		if !entry.Opaque {
			canonicalizeUUIDPath(r, "id")
		}
		var id, blockID string
		if entry.Kind != "" {
			if value := r.PathValue("id"); mentions.IsIDPrefix(value) {
				id = value
			}
		}
		if entry.Blocks {
			if value := r.PathValue("block_id"); mentions.IsIDPrefix(value) {
				blockID = value
			}
		}
		if id == "" && blockID == "" {
			handler(w, r)
			return
		}
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		viewer := refs.Viewer{Human: human, Session: core.RequestSession(r), Origins: s.Deps.Origins, Projects: seen, Documents: true}
		if !resolved || access.SeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		if id != "" {
			scope := refs.Scope{}
			if entry.WithinIssue {
				scope.IssueKey = r.PathValue("key")
			}
			if !s.resolvePathValue(w, r, "id", entry.Kind, scope, id, actor, viewer, itemNotFound(entry, id)) {
				return
			}
		}
		if blockID != "" {
			document, err := s.documentRefKey(r.Context(), r.PathValue("id"), viewer.Projects)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if document != "" {
				scope := refs.Scope{Document: document}
				if !s.resolvePathValue(w, r, "block_id", "block", scope, blockID, actor, viewer, prefixNotFound{code: entry.BlockNotFound}) {
					return
				}
			}
		}
		handler(w, r)
	}
}

type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

func (s *server) resolvePathValue(
	w http.ResponseWriter,
	r *http.Request,
	name, kind string,
	scope refs.Scope,
	prefix string,
	caller model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) bool {
	candidate, err := refs.ResolvePrefix(r.Context(), s.Deps.Store.Pool, caller.Recorded(), kind, scope, prefix, viewer)
	// The same rule as the read by a whole id (readableThreadAs): only a credential without the
	// person scope reads a direct conversation as the session `session=` names.
	if kind == "message" && !viewer.Human && viewer.Session != "" && !caller.Credential.Holds(model.ScopePerson) && namesDirectMessage(candidate, err) {
		if err := s.refuseNamedConversationSession(r.Context(), caller, viewer.Session); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.WriteIDPrefixError(w, r, err)
		return false
	}
	if candidate.ID == "" {
		if notFound.none {
			return true
		}
		message := notFound.message
		if message == "" {
			message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
		}
		core.WriteError(w, r, notFound.code, message)
		return false
	}
	r.SetPathValue(name, candidate.ID)
	return true
}

func namesDirectMessage(candidate refs.Candidate, err error) bool {
	if err == nil {
		return candidate.IssueKey == ""
	}
	var ambiguous *refs.ErrPrefixAmbiguous
	return errors.As(err, &ambiguous) && slices.ContainsFunc(ambiguous.Candidates, func(candidate refs.Candidate) bool {
		return candidate.IssueKey == ""
	})
}

func itemNotFound(entry core.IdRoute, prefix string) prefixNotFound {
	if entry.NoNotFound || !refs.CanStartUUID(prefix) {
		return prefixNotFound{none: true}
	}
	return prefixNotFound{code: entry.NotFound, message: entry.NotFoundMessage}
}

func (s *server) documentRefKey(ctx context.Context, id string, reads model.Viewer) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", nil
	}
	statement, args := `select ref_key from artifacts a where a.id = $1::uuid`, []any{id}
	if !reads.All {
		statement += ` and ` + access.DocumentClause("a", "$2")
		args = append(args, access.VisibilityArgument(reads))
	}
	var refKey string
	if err := s.Deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&refKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read the document %s a block prefix is matched within: %w", id, err)
	}
	return refKey, nil
}
