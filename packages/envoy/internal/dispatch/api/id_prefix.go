package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
		if id != "" && entry.Kind == "message" && !itemNotFound(entry, id).none && readsShortMessageThread(route) {
			r, err := s.resolveShortMessageRead(r, route, id, actor)
			if err != nil {
				s.WriteHandlerError(w, r, err)
			} else {
				handler(w, r)
			}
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
		missing, err := s.resolveShortIDs(r.Context(), s.Database(), entry, r, r.SetPathValue, id, blockID, actor, viewer)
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

func readsShortMessageThread(route core.ApiRoute) bool {
	if route.Method != http.MethodGet {
		return false
	}
	switch strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version)) {
	case "/issues/{key}/messages/{id}", "/messages/{id}", "/messages/{id}/blocks", "/messages/{id}/history", "/messages/{id}/corrections":
		return true
	}
	return false
}

type shortMessageReadKey struct{}

type shortMessageRead struct {
	id                string
	root              model.Message
	replies           []model.Message
	blocks            *queuedItemBlocks
	replacementTarget string
	sightRefusal      error
}

func shortMessageReadOf(ctx context.Context, id string) (*shortMessageRead, bool) {
	read, _ := ctx.Value(shortMessageReadKey{}).(*shortMessageRead)
	return read, read != nil && read.id == id
}

func (s *server) resolveShortMessageRead(r *http.Request, route core.ApiRoute, prefix string, caller model.Actor) (*http.Request, error) {
	short := refs.ShortID{Kind: "message", Prefix: prefix}
	if route.IDs.WithinIssue {
		short.Scope.IssueKey = r.PathValue("key")
	}
	pattern := strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))
	withThread := pattern == "/messages/{id}" || route.IDs.WithinIssue
	withBlocks := pattern == "/messages/{id}/blocks" ||
		route.Version == core.ApiV2 && withThread && slices.Contains(core.V2Query[messageReadV2Query](r).Include, "blocks")
	ctx := core.WithRequestViewer(r.Context(), caller)
	conversations := refs.ConversationsOf(ctx)
	if route.IDs.WithinIssue {
		// The issue route reads the selected issue message, even when its parent
		// belongs to a direct conversation. Keep the issue sight check below.
		conversations = refs.Conversations{Every: true}
	}
	var prefixes refs.PreparedMessagePrefixes
	var reads map[string]*shortMessageRead
	held, err := s.ReadMessageSnapshot(ctx, func(ctx context.Context, tx core.OneTripTx, viewer model.Viewer) error {
		recorded := caller.Recorded()
		prefixViewer := viewer
		if access.SeesEveryRow(viewer) {
			prefixViewer = *model.ServerViewer
		}
		var err error
		prefixes, err = refs.PrepareMessagePrefixes(ctx, tx, &recorded, refs.Viewer{
			Conversations: conversations, Origins: s.Deps.Origins, Projects: prefixViewer, Documents: true,
		}, []refs.ShortID{short})
		if err != nil {
			return err
		}
		ids := prefixes.PossibleIDs(short)
		if len(ids) == 0 {
			return nil
		}
		reads, err = s.prepareShortMessageReads(ctx, tx, caller, ids, route.IDs.WithinIssue, withThread, withBlocks)
		if err != nil {
			return err
		}
		_, human, _ := core.AdmittedCallerOf(r)
		if !browserRefusedLater(route, human) && !s.sightPassesUnread(route, r.PathValue("key"), caller, human, viewer, true) {
			for id, read := range reads {
				path := core.StepPath{"id": id, "key": r.PathValue("key")}
				read.sightRefusal, err = sightRowRefusal(ctx, tx, route, path, caller, viewer)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return r, err
	}
	candidate, err := prefixes.Candidate(held, conversations, short)
	if errors.Is(err, pgx.ErrNoRows) {
		missing := itemNotFound(*route.IDs, prefix)
		message := missing.message
		if message == "" {
			message = fmt.Sprintf("no message whose id starts with %q", prefix)
		}
		return r, &apicode.Refused{Code: missing.code, Message: message}
	}
	if err != nil {
		return r, err
	}
	read := reads[candidate.ID]
	if read == nil {
		return r, pgx.ErrNoRows
	}
	read.replacementTarget = prefixes.ReplacementTarget(short, candidate.ID)
	r = r.WithContext(context.WithValue(held, shortMessageReadKey{}, read))
	r.SetPathValue("id", candidate.ID)
	return r, nil
}

func (s *server) prepareShortMessageReads(ctx context.Context, tx core.OneTripTx, caller model.Actor, ids []string, withinIssue, withThread, withBlocks bool) (map[string]*shortMessageRead, error) {
	var threadRoots map[string]string
	if withinIssue {
		threadRoots = make(map[string]string, len(ids))
		for _, id := range ids {
			threadRoots[id] = id
		}
	} else {
		var err error
		threadRoots, err = refs.MessageThreadRoots(ctx, tx, ids)
		if err != nil {
			return nil, err
		}
	}
	unique := make(map[string]bool, len(threadRoots))
	for _, root := range threadRoots {
		unique[root] = true
	}
	roots, err := readShortMessageRoots(ctx, tx, slices.Sorted(maps.Keys(unique)))
	if err != nil {
		return nil, err
	}
	var replies map[string][]model.Message
	if withThread && len(roots) != 0 {
		var deliveries map[string][]model.MessageDelivery
		deliveries, replies, err = s.HydrateMessageThreadRows(ctx, tx, caller, roots)
		if err != nil {
			return nil, err
		}
		for index := range roots {
			roots[index].Deliveries = deliveries[roots[index].ID]
		}
	}
	byRoot := make(map[string]model.Message, len(roots))
	for _, root := range roots {
		byRoot[root.ID] = root
	}
	reads := make(map[string]*shortMessageRead, len(threadRoots))
	var batch pgx.Batch
	for id, rootID := range threadRoots {
		root, found := byRoot[rootID]
		if found {
			read := &shortMessageRead{id: id, root: root, replies: replies[rootID]}
			if withBlocks {
				read.blocks, err = s.queueItemBlocks(ctx, &batch, caller, refs.ItemMessage, id)
				if err != nil {
					return nil, err
				}
			}
			reads[id] = read
		}
	}
	if batch.Len() != 0 {
		if err := tx.SendBatchInOneTrip(ctx, &batch).Close(); err != nil {
			return nil, err
		}
	}
	return reads, nil
}

func readShortMessageRoots(ctx context.Context, q core.Queryer, ids []string) ([]model.Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select `+core.MessageColumns+` from messages where id = any($1::text[]::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := make([]model.Message, 0, len(ids))
	for rows.Next() {
		root, err := core.ScanMessage(rows)
		if err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	return roots, rows.Err()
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
	missing, err := s.resolveShortIDs(ctx, q, *route.IDs, resolved, set, id, blockID, caller.Actor, viewer)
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
) (*apicode.Refused, error) {
	whole, err := s.WholeID(ctx, q, kind, scope, prefix, caller, viewer)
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
