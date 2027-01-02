package requestkit

import (
	"context"
	"errors"
	"fmt"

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

func CanonicalizeUUIDPath(entry routing.IDRoute, path core.PathValues, set func(name, value string)) {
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

func ShortIDs(entry routing.IDRoute, path core.PathValues) (id, blockID string) {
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

func ResolveShortIDs(
	ctx context.Context,
	q core.Queryer,
	entry routing.IDRoute,
	hook func(ctx context.Context, viewer any, path routing.PathValues, hole, prefix string) (string, error),
	path core.PathValues,
	set func(name, value string),
	id, blockID string,
	sees model.Viewer,
	wholeID core.WholeIDRead,
) (*apicode.Refused, error) {
	whole := func(name, kind string, scope refs.Scope, prefix string) (string, error) {
		if hook != nil {
			return hook(ctx, sees, path, name, prefix)
		}
		return wholeID(kind, scope, prefix)
	}
	if id != "" {
		scope := refs.Scope{}
		if entry.WithinIssue {
			scope.IssueKey = path.PathValue("key")
		}
		named, err := whole("id", entry.Kind, scope, id)
		if err != nil {
			return nil, err
		}
		if missing := setWholeID(set, "id", entry.Kind, id, named, itemNotFound(entry, id)); missing != nil {
			return missing, nil
		}
	}
	if blockID == "" {
		return nil, nil
	}
	document, err := documentRefKey(ctx, q, path.PathValue("id"), sees)
	if err != nil || document == "" {
		return nil, err
	}
	named, err := whole("block_id", "block", refs.Scope{Document: document}, blockID)
	if err != nil {
		return nil, err
	}
	return setWholeID(set, "block_id", "block", blockID, named, prefixNotFound{code: entry.BlockNotFound}), nil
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
	CanonicalizeUUIDPath(*route.IDs, resolved, set)
	id, blockID := ShortIDs(*route.IDs, resolved)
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
	missing, err := ResolveShortIDs(ctx, q, *route.IDs, route.Hooks.ID, resolved, set, id, blockID, viewer.Projects, wholeID)
	return missing == nil && err == nil, err
}

// ItemID is the id that written, a filter of a list, names as the path of entry would name it: a part
// of an id stands for the one item that the caller sees in q whose id begins so.
func (s *Server) ItemID(ctx context.Context, q core.Queryer, entry routing.IDRoute, written string) (string, error) {
	path := core.StepPath{"id": written}
	set := func(name, value string) { path[name] = value }
	CanonicalizeUUIDPath(entry, path, set)
	prefix, _ := ShortIDs(entry, path)
	if prefix == "" {
		return path["id"], nil
	}
	actor, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return "", core.ErrNoAdmittedCaller
	}
	_, seen, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return "", err
	}
	person, proven := refs.DirectPostReader(actor)
	viewer := refs.Viewer{Human: person, Session: proven, Origins: s.Deps.Origins, Projects: seen, Documents: true}
	if access.SeesEveryRow(seen) {
		viewer.Projects = *model.ServerViewer
	}
	missing, err := ResolveShortIDs(ctx, q, entry, nil, path, set, prefix, "", viewer.Projects, func(kind string, scope refs.Scope, prefix string) (string, error) {
		return core.WholeID(ctx, q, kind, scope, prefix, actor, viewer)
	})
	if err == nil && missing != nil {
		err = missing
	}
	return path["id"], err
}

type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

func setWholeID(set func(name, value string), name, kind, prefix, whole string, notFound prefixNotFound) *apicode.Refused {
	if whole == "" {
		if notFound.none {
			return nil
		}
		message := notFound.message
		if message == "" {
			message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
		}
		return &apicode.Refused{Code: notFound.code, Message: message}
	}
	set(name, whole)
	return nil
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
