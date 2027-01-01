package requestkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func canonicalizeUUIDPath(entry routing.IDRoute, path core.PathValues, set func(name, value string)) {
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

func (s *Server) ResolveIDPrefixes(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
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
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		resolve := func(ctx context.Context, q core.Queryer, seen model.Viewer) (*apicode.Refused, error) {
			viewer := refs.Viewer{Human: human, Session: core.RequestSession(r), Origins: s.Deps.Origins, Projects: seen, Documents: true}
			if !resolved || access.SeesEveryRow(seen) {
				viewer.Projects = *model.ServerViewer
			}
			return s.resolveShortIDs(ctx, q, entry, r, r.SetPathValue, id, blockID, actor, viewer)
		}
		missing, err := resolve(r.Context(), s.Database(), seen)
		if _, several := errors.AsType[*refs.ErrPrefixAmbiguous](err); several {
			if id != "" {
				r.SetPathValue("id", id)
			}
			ctx := r.Context()
			err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
				if ctx, seen, err = core.SnapshotViewerOf(ctx, tx); err != nil {
					return err
				}
				missing, err = resolve(ctx, tx, seen)
				return err
			})
			r = r.WithContext(ctx)
		}
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case missing != nil:
			s.WriteHandlerError(w, r, missing)
		default:
			if unknown := itemNotFound(entry, id); route.SightInSnapshot && id != "" && !unknown.none {
				resolved := r
				r = r.WithContext(core.WithUnknownPrefix(r.Context(), func() error {
					resolved.SetPathValue("id", id)
					return unknown.refusal(entry.Kind, id)
				}))
			}
			handler(w, r)
		}
	}
}

func shortIDs(entry routing.IDRoute, path core.PathValues) (id, blockID string) {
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

func (s *Server) resolveShortIDs(
	ctx context.Context,
	q core.Queryer,
	entry routing.IDRoute,
	path core.PathValues,
	set func(name, value string),
	id, blockID string,
	caller model.Actor,
	viewer refs.Viewer,
) (*apicode.Refused, error) {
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

func (s *Server) ResolveStepPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep) (readable bool, err error) {
	route := step.Route
	if route.IDs == nil {
		return true, nil
	}
	names := routing.PatternWildcards(route.Pattern)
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
	viewer := refs.Viewer{Human: caller.Human, Origins: s.Deps.Origins, Projects: caller.Viewer}
	if access.SeesEveryRow(caller.Viewer) {
		viewer.Projects = *model.ServerViewer
	}
	missing, err := s.resolveShortIDs(ctx, q, *route.IDs, resolved, set, id, blockID, caller.Actor, viewer)
	return missing == nil && err == nil, err
}

type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

func (s *Server) resolvePathValue(
	ctx context.Context,
	q core.Queryer,
	set func(name, value string),
	name, kind string,
	scope refs.Scope,
	prefix string,
	caller model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) (*apicode.Refused, error) {
	whole, err := s.WholeID(ctx, q, kind, scope, prefix, caller, viewer)
	if err != nil {
		return nil, err
	}
	if whole == "" {
		if notFound.none {
			return nil, nil
		}
		return notFound.refusal(kind, prefix), nil
	}
	set(name, whole)
	return nil, nil
}

func (n prefixNotFound) refusal(kind, prefix string) *apicode.Refused {
	message := n.message
	if message == "" {
		message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
	}
	return &apicode.Refused{Code: n.code, Message: message}
}

func itemNotFound(entry routing.IDRoute, prefix string) prefixNotFound {
	if !refs.CanStartUUID(prefix) {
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
