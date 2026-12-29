package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func writeAmbiguousID(w http.ResponseWriter, r *http.Request, ambiguous *refs.ErrPrefixAmbiguous) {
	candidates := ambiguous.Candidates
	shapeBuilt(wantsDisplayTrees(r), func(reader *displayTreeReader) {
		for index := range candidates {
			if candidate := &candidates[index]; candidate.Kind != "artifact" {
				reader.firstLineIn(texttrees.ModeOfKind(candidate.Kind), &candidate.FirstLineTree, candidate.FirstLine, candidate.FirstLinePiece)
			}
		}
	})
	code, status := refusalPair(r, apicode.IDAmbiguous)
	WriteJSON(w, status, ambiguousIDError{
		Candidates: candidates,
		Code:       code,
		Error:      ambiguous.Error(),
	})
}

func (route apiRoute) answersAmbiguousID() bool {
	if route.IDs != nil && resolves(*route.IDs) {
		return true
	}
	return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Code == apicode.IDAmbiguous
	})
}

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

func (s *server) resolveIDPrefixes(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil {
		return handler
	}
	entry := *route.IDs
	return func(w http.ResponseWriter, r *http.Request) {
		canonicalizeUUIDPath(r, "id")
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
		actor, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		session, ok := s.directReader(w, r, actor)
		if !ok {
			return
		}
		person, _ := refs.DirectPostReader(actor)
		viewer := refs.Viewer{Human: person, Session: session, Origins: s.deps.Origins, Projects: seen, Documents: true}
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
				s.writeHandlerError(w, r, err)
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
	whole, err := s.wholeID(r, kind, scope, prefix, caller.Recorded(), viewer)
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) && !viewer.Human && viewer.Session != "" {
		if err := s.refuseAmbiguousDirectPosts(r.Context(), caller, viewer.Session, ambiguous.Candidates); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
	}
	if err != nil {
		s.writeIDPrefixError(w, r, err)
		return false
	}
	if whole == "" {
		if notFound.none {
			return true
		}
		message := notFound.message
		if message == "" {
			message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
		}
		writeError(w, r, notFound.code, message)
		return false
	}
	r.SetPathValue(name, whole)
	return true
}

func (s *server) refuseAmbiguousDirectPosts(ctx context.Context, caller model.Actor, session string, candidates []refs.Candidate) error {
	for _, candidate := range candidates {
		if candidate.Kind != "comment" || candidate.IssueKey != "" {
			continue
		}
		direct, _, _, _, err := s.directPostOwner(ctx, candidate.ID)
		if err != nil {
			return err
		}
		if direct {
			return s.refuseNamedConversationSession(ctx, caller, session)
		}
	}
	return nil
}

func (s *server) wholeID(
	r *http.Request,
	kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(r.Context(), s.deps.Store.Pool, who, kind, scope, prefix, viewer)
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		ctx, confirmed, confirmErr := s.withConfirmedSuccessors(r, viewer, ambiguous.Candidates)
		if confirmErr != nil {
			return "", confirmErr
		}
		if confirmed {
			candidate, err = refs.ResolvePrefix(ctx, s.deps.Store.Pool, who, kind, scope, prefix, viewer)
		}
	}
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
}

func (s *server) withConfirmedSuccessors(r *http.Request, viewer refs.Viewer, candidates []refs.Candidate) (context.Context, bool, error) {
	ctx := r.Context()
	if viewer.Human || viewer.Session == "" {
		return ctx, false, nil
	}
	asked := map[string]bool{}
	confirmed := false
	for _, candidate := range candidates {
		if candidate.Kind != "comment" || candidate.FirstLine != "" || candidate.DeletedAt != nil {
			continue
		}
		direct, owner, head, _, err := s.directPostOwner(ctx, candidate.ID)
		if err != nil {
			return nil, false, err
		}
		if !direct || asked[owner] {
			continue
		}
		asked[owner] = true
		_, successor, err := s.inDirectConversation(r, owner, head, viewer.Session)
		if err != nil {
			slog.Warn("dispatch: ask the listener whether an id prefix's caller succeeds a direct post's session; the post's first line stays out of the ambiguous answer",
				"post", candidate.ID, "error", err)
			continue
		}
		if successor {
			ctx = refs.WithConfirmedSuccessorOf(ctx, owner)
			confirmed = true
		}
	}
	return ctx, confirmed, nil
}

func (s *server) writeIDPrefixError(w http.ResponseWriter, r *http.Request, err error) {
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		writeAmbiguousID(w, r, ambiguous)
		return
	}
	s.writeHandlerError(w, r, err)
}

func itemNotFound(entry idRoute, prefix string) prefixNotFound {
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
	if err := s.deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&refKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read the document %s a block prefix is matched within: %w", id, err)
	}
	return refKey, nil
}
