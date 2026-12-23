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

// answersAmbiguousID reports whether the route can answer 409 ID_AMBIGUOUS (writeAmbiguousID),
// which is whether it resolves an id written short: one in its path, which the prefix layer
// resolves where the route's IDs name a kind or a block (resolveIDPrefixes), or one its query
// carries, which its handler resolves and refuses through writeIDPrefixError - the reference of
// a references read (wholeReference) and the source of a question map (readQuestionMapWithTag).
// A route of the second kind declares the code among its Refusals (refPrefixAmbiguousRefusal),
// which a /api/v1 route file states as routeDecl.ResolvesQueryIDPrefix and v1Route copies there.
// The OpenAPI emitter reads this for the code an operation lists (openAPIOperationCodes) and for
// the body its 409 declares (responses), so the two cannot disagree.
func (route apiRoute) answersAmbiguousID() bool {
	if route.IDs != nil && route.IDs.resolves() {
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
		actor, human, err := s.optionalActor(r)
		if err != nil {
			handler(w, r)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human}))
		r, seen, resolved, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		who := actor.Recorded()
		viewer := refs.Viewer{Human: human, Session: requestSession(r), Origins: s.deps.Origins, Projects: seen, Documents: true}
		if !resolved || viewerSeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		if id != "" {
			scope := refs.Scope{}
			if entry.WithinIssue {
				scope.IssueKey = r.PathValue("key")
			}
			if !s.resolvePathValue(w, r, "id", entry.Kind, scope, id, who, viewer, itemNotFound(entry, id)) {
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
				if !s.resolvePathValue(w, r, "block_id", "block", scope, blockID, who, viewer, prefixNotFound{code: entry.BlockNotFound}) {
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
	who model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) bool {
	whole, err := s.wholeID(r.Context(), kind, scope, prefix, who, viewer)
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

func (s *server) wholeID(
	ctx context.Context,
	kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(ctx, s.deps.Store.Pool, who, kind, scope, prefix, viewer)
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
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
