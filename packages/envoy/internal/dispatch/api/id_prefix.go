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

func (route apiRoute) answersAmbiguousID() bool {
	if route.IDs != nil && resolves(*route.IDs) {
		return true
	}
	return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Code == apicode.IDAmbiguous
	})
}

func canonicalizeUUIDPath(r *http.Request, name string) {
	if canonical, respelled := canonicalUUIDSpelling(r.PathValue(name)); respelled {
		r.SetPathValue(name, canonical)
	}
}

func canonicalUUIDSpelling(value string) (string, bool) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return value, false
	}
	canonical := parsed.String()
	return canonical, canonical != value
}

func (s *server) resolveIDPrefixes(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil {
		return handler
	}
	entry := *route.IDs
	return func(w http.ResponseWriter, r *http.Request) {
		canonicalizeUUIDPath(r, "id")
		id, blockID := shortIDs(entry, r)
		if id == "" && blockID == "" {
			handler(w, r)
			return
		}
		actor, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		viewer := refs.Viewer{Human: human, Session: requestSession(r), Origins: s.deps.Origins, Projects: seen, Documents: true}
		if !resolved || access.SeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		missing, err := s.resolveShortIDs(r.Context(), s.deps.Store.Pool, entry, r, r.SetPathValue, id, blockID, actor, viewer)
		switch {
		case err != nil:
			s.writeHandlerError(w, r, err)
		case missing != nil:
			s.writeHandlerError(w, r, missing)
		default:
			handler(w, r)
		}
	}
}

func shortIDs(entry idRoute, path pathValues) (id, blockID string) {
	if entry.Kind != "" {
		if value := path.PathValue("id"); mentions.IsIDPrefix(value) {
			id = value
		}
	}
	if entry.Blocks {
		if value := path.PathValue("block_id"); mentions.IsIDPrefix(value) {
			blockID = value
		}
	}
	return id, blockID
}

func (s *server) resolveShortIDs(
	ctx context.Context,
	q queryer,
	entry idRoute,
	path pathValues,
	set func(name, value string),
	id, blockID string,
	caller model.Actor,
	viewer refs.Viewer,
) (*apiError, error) {
	if id != "" {
		scope := refs.Scope{}
		if entry.WithinIssue {
			scope.IssueKey = path.PathValue("key")
		}
		if missing, err := s.resolvePathValue(ctx, q, set, "id", entry.Kind, scope, id, caller, viewer, itemNotFound(entry, id)); err != nil || missing != nil {
			return missing, err
		}
	}
	if blockID == "" {
		return nil, nil
	}
	document, err := documentRefKey(ctx, q, path.PathValue("id"), viewer.Projects)
	if err != nil || document == "" {
		return nil, err
	}
	return s.resolvePathValue(ctx, q, set, "block_id", "block", refs.Scope{Document: document}, blockID, caller, viewer, prefixNotFound{code: entry.BlockNotFound})
}

func (s *server) resolveStepPrefixes(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep) (readable bool, err error) {
	route := step.route
	if route.IDs == nil {
		return true, nil
	}
	names := PatternWildcards(route.Pattern)
	resolved := make(stepPath, len(names))
	for _, name := range names {
		resolved[name] = step.path.PathValue(name)
	}
	step.path = resolved
	if canonical, respelled := canonicalUUIDSpelling(resolved["id"]); respelled {
		resolved["id"] = canonical
	}
	id, blockID := shortIDs(*route.IDs, resolved)
	if id == "" && blockID == "" {
		return true, nil
	}
	viewer := refs.Viewer{Human: caller.human, Origins: s.deps.Origins, Projects: caller.viewer}
	if access.SeesEveryRow(caller.viewer) {
		viewer.Projects = *model.ServerViewer
	}
	if id != "" && step.linked != (refs.Scope{}) {
		whole, err := s.wholeID(ctx, q, route.IDs.Kind, step.linked, id, caller.actor, viewer)
		if err != nil || whole == "" {
			return false, err
		}
		resolved["id"], id = whole, ""
	}
	missing, err := s.resolveShortIDs(ctx, q, *route.IDs, resolved, func(name, value string) { resolved[name] = value }, id, blockID, caller.actor, viewer)
	return missing == nil && err == nil, err
}

type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

func (s *server) resolvePathValue(
	ctx context.Context,
	q queryer,
	set func(name, value string),
	name, kind string,
	scope refs.Scope,
	prefix string,
	caller model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) (*apiError, error) {
	whole, err := s.wholeID(ctx, q, kind, scope, prefix, caller, viewer)
	if err != nil {
		return nil, err
	}
	if whole == "" {
		if notFound.none {
			return nil, nil
		}
		message := notFound.message
		if message == "" {
			message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
		}
		return &apiError{code: notFound.code, message: message}, nil
	}
	set(name, whole)
	return nil, nil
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

func (s *server) wholeID(
	ctx context.Context,
	q queryer,
	kind string,
	scope refs.Scope,
	prefix string,
	caller model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(ctx, q, caller.Recorded(), kind, scope, prefix, viewer)
	if kind == "message" && !viewer.Human && viewer.Session != "" && !caller.Credential.Holds(model.ScopePerson) && namesDirectMessage(candidate, err) {
		if err := s.refuseNamedConversationSession(ctx, q, caller, viewer.Session); err != nil {
			return "", err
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

func itemNotFound(entry idRoute, prefix string) prefixNotFound {
	if entry.NoNotFound || !refs.CanStartUUID(prefix) {
		return prefixNotFound{none: true}
	}
	return prefixNotFound{code: entry.NotFound, message: entry.NotFoundMessage}
}

func documentRefKey(ctx context.Context, q queryer, id string, reads model.Viewer) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", nil
	}
	statement, args := `select ref_key from artifacts a where a.id = $1::uuid`, []any{id}
	if !reads.All {
		statement += ` and ` + access.DocumentClause("a", "$2")
		args = append(args, access.VisibilityArgument(reads))
	}
	var refKey string
	if err := q.QueryRow(ctx, statement, args...).Scan(&refKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read the document %s a block prefix is matched within: %w", id, err)
	}
	return refKey, nil
}
