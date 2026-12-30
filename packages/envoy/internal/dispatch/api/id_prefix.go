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

func (s *server) resolveIDPrefixes(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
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
		actor, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		viewer := refs.Viewer{Conversations: refs.ConversationsOf(r.Context()), Origins: s.Deps.Origins, Projects: seen, Documents: true}
		if !resolved || access.SeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		missing, err := s.resolveShortIDs(r.Context(), s.Deps.Store.Pool, entry, r, r.SetPathValue, id, blockID, actor, viewer)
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

func (s *server) resolveShortIDs(
	ctx context.Context,
	q core.Queryer,
	entry core.IdRoute,
	path core.PathValues,
	set func(name, value string),
	id, blockID string,
	caller model.Actor,
	viewer refs.Viewer,
) (*core.ApiError, error) {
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
	if canonical, respelled := canonicalUUIDSpelling(resolved["id"]); respelled {
		resolved["id"] = canonical
	}
	id, blockID := shortIDs(*route.IDs, resolved)
	if id == "" && blockID == "" {
		return true, nil
	}
	viewer := refs.Viewer{Conversations: refs.Conversations{Every: caller.Actor.Credential.Holds(model.ScopePerson)}, Origins: s.Deps.Origins, Projects: caller.Viewer}
	if access.SeesEveryRow(caller.Viewer) {
		viewer.Projects = *model.ServerViewer
	}
	if id != "" && step.Linked != (refs.Scope{}) {
		whole, err := s.WholeID(ctx, q, route.IDs.Kind, step.Linked, id, caller.Actor, viewer)
		if err != nil || whole == "" {
			return false, err
		}
		resolved["id"], id = whole, ""
	}
	missing, err := s.resolveShortIDs(ctx, q, *route.IDs, resolved, func(name, value string) { resolved[name] = value }, id, blockID, caller.Actor, viewer)
	return missing == nil && err == nil, err
}

type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

func (s *server) resolvePathValue(
	ctx context.Context,
	q core.Queryer,
	set func(name, value string),
	name, kind string,
	scope refs.Scope,
	prefix string,
	caller model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) (*core.ApiError, error) {
	check, _ := ctx.Value(conversationSessionCheckKey{}).(conversationSessionCheck)
	var whole string
	var err error
	if kind == "message" && check.err != nil {
		viewer.Conversations = refs.Conversations{Session: check.session}
		var candidate refs.Candidate
		candidate, err = refs.ResolvePrefix(ctx, q, caller.Recorded(), kind, scope, prefix, viewer)
		if namesDirectMessage(candidate, err) {
			return nil, check.err
		}
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		whole = candidate.ID
	} else {
		whole, err = s.WholeID(ctx, q, kind, scope, prefix, caller, viewer)
	}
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
		return &core.ApiError{Code: notFound.code, Message: message}, nil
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
