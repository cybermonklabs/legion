package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func canonicalizeUUIDPath(entry core.IdRoute, path core.PathValues, set func(name, value string)) {
	if entry.Opaque {
		return
	}
	if canonical, respelled := canonicalUUIDSpelling(path.PathValue("id")); respelled {
		set("id", canonical)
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

func (s *server) resolveIDPrefixes(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil {
		return handler
	}
	entry := *route.IDs
	return func(w http.ResponseWriter, r *http.Request) {
		canonicalizeUUIDPath(entry, r, r.SetPathValue)
		id, blockID := shortIDs(entry, r)
		if id == "" && blockID == "" {
			handler(w, r)
			return
		}
		actor, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		session := core.RequestSession(r)
		if entry.Kind == "comment" {
			if session, ok = (&conversations.Server{Server: s.Server}).DirectReader(w, r, actor); !ok {
				return
			}
		}
		person, _ := refs.DirectPostReader(actor)
		viewer := refs.Viewer{Human: person, Session: session, Origins: s.Deps.Origins, Projects: seen, Documents: true}
		if !resolved || access.SeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		missing, err := resolveShortIDs(r.Context(), s.Database(), entry, r, r.SetPathValue, id, blockID, viewer.Projects,
			func(kind string, scope refs.Scope, prefix string) (string, error) {
				whole, err := s.RequestWholeID(r, kind, scope, prefix, actor, viewer)
				return whole, s.ambiguousDirectPostRefusal(r.Context(), actor, viewer, err)
			})
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case missing != nil:
			s.WriteHandlerError(w, r, missing)
		default:
			handler(w, r)
		}
	}
}

func shortIDs(entry core.IdRoute, path core.PathValues) (id, blockID string) {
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

type wholeIDRead func(kind string, scope refs.Scope, prefix string) (string, error)

func resolveShortIDs(
	ctx context.Context,
	q core.Queryer,
	entry core.IdRoute,
	path core.PathValues,
	set func(name, value string),
	id, blockID string,
	sees model.Viewer,
	wholeID wholeIDRead,
) (*apicode.Refused, error) {
	if id != "" {
		scope := refs.Scope{}
		if entry.WithinIssue {
			scope.IssueKey = path.PathValue("key")
		}
		if missing, err := resolvePathValue(set, "id", entry.Kind, scope, id, wholeID, itemNotFound(entry, id)); err != nil || missing != nil {
			return missing, err
		}
	}
	if blockID == "" {
		return nil, nil
	}
	document, err := documentRefKey(ctx, q, path.PathValue("id"), sees)
	if err != nil || document == "" {
		return nil, err
	}
	return resolvePathValue(set, "block_id", "block", refs.Scope{Document: document}, blockID, wholeID, prefixNotFound{code: entry.BlockNotFound})
}

func (s *server) resolveStepPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep) (readable bool, err error) {
	route := step.Route
	if route.IDs == nil {
		return true, nil
	}
	names := core.PatternWildcards(route.Pattern)
	resolved := make(core.StepPath, len(names))
	for _, name := range names {
		resolved[name] = step.Path.PathValue(name)
	}
	step.Path = resolved
	set := func(name, value string) { resolved[name] = value }
	canonicalizeUUIDPath(*route.IDs, resolved, set)
	id, blockID := shortIDs(*route.IDs, resolved)
	if id == "" && blockID == "" {
		return true, nil
	}
	person, proven := refs.DirectPostReader(caller.Actor)
	viewer := refs.Viewer{Human: person, Session: proven, Origins: s.Deps.Origins, Projects: caller.Viewer, Documents: true}
	if access.SeesEveryRow(caller.Viewer) {
		viewer.Projects = *model.ServerViewer
	}
	wholeID := func(kind string, scope refs.Scope, prefix string) (string, error) {
		return core.WholeID(ctx, q, kind, scope, prefix, caller.Actor, viewer)
	}
	if id != "" && step.Linked != (refs.Scope{}) {
		whole, err := wholeID(route.IDs.Kind, step.Linked, id)
		if err != nil || whole == "" {
			return false, err
		}
		resolved["id"], id = whole, ""
	}
	missing, err := resolveShortIDs(ctx, q, *route.IDs, resolved, set, id, blockID, viewer.Projects, wholeID)
	return missing == nil && err == nil, err
}

type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

func resolvePathValue(
	set func(name, value string), name, kind string, scope refs.Scope, prefix string, wholeID wholeIDRead, notFound prefixNotFound,
) (*apicode.Refused, error) {
	whole, err := wholeID(kind, scope, prefix)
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
		return &apicode.Refused{Code: notFound.code, Message: message}, nil
	}
	set(name, whole)
	return nil, nil
}

func (s *server) ambiguousDirectPostRefusal(ctx context.Context, caller model.Actor, viewer refs.Viewer, err error) error {
	var ambiguous *refs.ErrPrefixAmbiguous
	if !errors.As(err, &ambiguous) || viewer.Human || viewer.Session == "" {
		return err
	}
	for _, candidate := range ambiguous.Candidates {
		if candidate.Kind != "comment" || candidate.IssueKey != "" {
			continue
		}
		direct, _, _, _, readErr := core.DirectPostOwner(ctx, s.Database(), candidate.ID)
		if readErr != nil {
			return readErr
		}
		if direct {
			if refusal := s.RefuseNamedConversationSession(ctx, s.Database(), caller, viewer.Session); refusal != nil {
				return refusal
			}
			return err
		}
	}
	return err
}

func itemNotFound(entry core.IdRoute, prefix string) prefixNotFound {
	if entry.NoNotFound || !refs.CanStartUUID(prefix) {
		return prefixNotFound{none: true}
	}
	return prefixNotFound{code: entry.NotFound, message: entry.NotFoundMessage}
}

func documentRefKey(ctx context.Context, q core.Queryer, id string, reads model.Viewer) (string, error) {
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
