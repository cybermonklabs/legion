package access

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	seenIssueStatement       = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	unseenDocumentsStatement = `select a.id::text from artifacts a where a.id = any($1::uuid[]) and (` + access.DocumentClause("a", "$2") + `) is not true`
	unseenAsksStatement      = `select a.id::text from ` + askrows.Sight("$2") + ` a where a.id = any($1::uuid[]) and not a.sees`
	unseenThreadsStatement   = unseenAsksStatement + `
		union all
		select t.thread_id::text from user_threads t
		where t.thread_id = any($1::uuid[]) and t.project_key is not null and not ` + inboxsql.ThreadVisible("t.project_key", "$2") + `
		union all
		select m.id::text from messages m
		where m.id = any($1::uuid[]) and m.issue_key is null and (` + core.MarkedMessageSeen("m", "$2") + `) is not true`
	unseenThreadStatement = `select exists (` + unseenThreadsStatement + `)`
)

func HoldsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

type HidingResolver func(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error)

func askUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	found, sees, err := core.ReadAskSeen(ctx, q, path.PathValue("id"), viewer)
	return found && !sees, err
}

func threadUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	id, named := access.CanonicalID(path.PathValue("id"))
	if !named {
		return false, nil
	}
	var unseen bool
	if err := q.QueryRow(ctx, unseenThreadStatement, []string{id}, access.VisibilityArgument(viewer)).Scan(&unseen); err != nil {
		return false, fmt.Errorf("read whether the caller sees the thread %s: %w", id, err)
	}
	return unseen, nil
}

func markedTargetUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	switch path.PathValue("kind") {
	case "ask", "thread":
		return askUnseen(ctx, q, path, viewer)
	case "document":
		found, sees, err := core.ReadSightRow(ctx, q, routing.ProjectPathArtifact, path, viewer)
		return found && !sees, err
	case "issue":
		return issueMissingOrUnseen(ctx, q, path, viewer)
	}
	return false, nil
}

func issueMissingOrUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	key := PathIssueKey(path)
	found, sees, err := core.ScanSeen(q.QueryRow(ctx, seenIssueStatement, key, access.VisibilityArgument(viewer)), "the issue "+key)
	return !found || !sees, err
}

// HideUnseenIssue marks the issue of path as hidden where viewer does not see it, for a handler that
// reads the caller's access again.
func HideUnseenIssue(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (context.Context, error) {
	if access.SeesEveryRow(viewer) {
		return ctx, nil
	}
	hide, err := issueMissingOrUnseen(asof.WithoutCut(ctx), q, path, viewer)
	if err != nil || !hide {
		return ctx, err
	}
	return access.Hide(ctx, nil, []string{PathIssueKey(path)}), nil
}

func PathIssueKey(path core.PathValues) string {
	if path.PathValue("kind") == "issue" {
		return path.PathValue("id")
	}
	return path.PathValue("key")
}

func (s *Server) SeenTargetOf(route core.ApiRoute, handler http.HandlerFunc) (HidingResolver, http.HandlerFunc) {
	switch {
	case HoldsSegments(route.RowAddress().Pattern, "/me/threads/{id}"):
		return threadUnseen, MarkedByID(handler, noContentAnswer)
	case route.IDs != nil && route.IDs.Kind == "ask":
		return askUnseen, MarkedByID(handler, missingAskAnswer(*route.IDs))
	case HoldsSegments(route.RowAddress().Pattern, "/marks/{kind}/{id}"):
		byID, byKey := MarkedByID(handler, missingMarkAnswer), markedByKey(handler)
		return markedTargetUnseen, func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("kind") == "issue" {
				byKey(w, r)
				return
			}
			byID(w, r)
		}
	case route.TargetsPathIssue:
		return issueMissingOrUnseen, markedByKey(handler)
	}
	return nil, nil
}

// MissingTargetAnswer is what a route whose target the gate marks as hidden answers for a row that is not there, and nil
// for every other route.
func (s *Server) MissingTargetAnswer(route core.ApiRoute) http.HandlerFunc {
	switch {
	case !s.HeldByTheHiddenTargetCheck(route):
		return nil
	case HoldsSegments(route.RowAddress().Pattern, "/me/threads/{id}"):
		return noContentAnswer
	case route.IDs != nil && route.IDs.Kind == "ask":
		return missingAskAnswer(*route.IDs)
	case HoldsSegments(route.RowAddress().Pattern, "/marks/{kind}/{id}"):
		return missingMarkAnswer
	}
	return func(w http.ResponseWriter, r *http.Request) {
		err := error(pgx.ErrNoRows)
		if route.Version == core.ApiV2 {
			err = core.IssueNotFoundV2(r.PathValue("key"))
		}
		s.WriteHandlerError(w, r, err)
	}
}

func (s *Server) HeldByTheHiddenTargetCheck(route core.ApiRoute) bool {
	hides, _ := s.SeenTargetOf(route, nil)
	return hides != nil
}

func MarkedByID(handler, missing http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if marked, ok := markPathIDHidden(r); ok {
			handler(w, marked)
			return
		}
		missing(w, r)
	}
}

func missingAskAnswer(ids routing.IDRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		core.WriteError(w, r, ids.NotFound, askroutes.NoAsk(r.PathValue("id")).Message)
	}
}

func noContentAnswer(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func missingMarkAnswer(w http.ResponseWriter, r *http.Request) {
	switch id := r.PathValue("id"); r.PathValue("kind") {
	case "document":
		core.WriteError(w, r, apicode.ArtifactNotFound, "artifact not found")
	case "thread":
		core.WriteError(w, r, apicode.ThreadNotFound, core.NoThreadText(id))
	default:
		core.WriteError(w, r, apicode.AskNotFound, askroutes.NoAsk(id).Message)
	}
}

func markPathIDHidden(r *http.Request) (*http.Request, bool) {
	id, ok := access.CanonicalID(r.PathValue("id"))
	if !ok {
		return r, false
	}
	return MarkHidden(r, []string{id}, nil), true
}

func markedByKey(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, MarkHidden(r, nil, []string{PathIssueKey(r)}))
	}
}

func (s *Server) MarkHiddenTargets(r *http.Request, documents, asks []string) (*http.Request, error) {
	if len(documents) == 0 && len(asks) == 0 {
		return r, nil
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return r, core.ErrNoAdmittedCaller
	}
	r = core.RequestWithViewer(r, caller)
	hiddenDocuments, err := s.unseen(r.Context(), unseenDocumentsStatement, documents)
	if err != nil {
		return r, err
	}
	hiddenAsks, err := s.unseen(r.Context(), unseenAsksStatement, asks)
	if err != nil {
		return r, err
	}
	if len(hiddenDocuments) == 0 && len(hiddenAsks) == 0 {
		return r, nil
	}
	return MarkHidden(r, slices.Concat(hiddenDocuments, hiddenAsks), nil), nil
}

func (s *Server) MarkHiddenThreads(r *http.Request, threads []string) (*http.Request, error) {
	hidden, err := s.unseen(r.Context(), unseenThreadsStatement, threads)
	if err != nil || len(hidden) == 0 {
		return r, err
	}
	return MarkHidden(r, hidden, nil), nil
}

func (s *Server) unseen(ctx context.Context, statement string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return nil, err
	}
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := s.Deps.Store.Pool.Query(asof.WithoutCut(ctx), statement, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which rows a request names its caller does not see: %w", err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which rows a request names its caller does not see: %w", err)
	}
	return unseen, nil
}

func MarkHidden(r *http.Request, ids, issues []string) *http.Request {
	return r.WithContext(access.Hide(r.Context(), ids, issues))
}

func (s *Server) WithinSeenTarget(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	hides, hidden := (&Server{Server: s.Server}).SeenTargetOf(route, handler)
	if hides == nil {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r = core.RequestWithViewer(r, caller)
		viewer, err := s.RequestViewer(r.Context())
		if err != nil {
			s.WriteAuthenticationError(w, r, core.ViewerReadRefusal(err))
			return
		}
		if access.SeesEveryRow(viewer) {
			handler(w, r)
			return
		}
		stop := core.AuthTimeOf(r.Context()).Span()
		hide, err := hides(asof.WithoutCut(r.Context()), s.Deps.Store.Pool, r, viewer)
		stop()
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case hide:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

func (s *Server) SeenStepTarget(ctx context.Context, q core.Queryer, route *core.ApiRoute, path core.PathValues, viewer model.Viewer) (context.Context, error) {
	hides, _ := (&Server{Server: s.Server}).SeenTargetOf(*route, nil)
	if hides == nil || access.SeesEveryRow(viewer) {
		return ctx, nil
	}
	stop := core.AuthTimeOf(ctx).Span()
	hide, err := hides(asof.WithoutCut(ctx), q, path, viewer)
	stop()
	if err != nil || !hide {
		return ctx, err
	}
	if id, named := access.CanonicalID(path.PathValue("id")); named {
		return access.Hide(ctx, []string{id}, nil), nil
	}
	return access.Hide(ctx, nil, []string{PathIssueKey(path)}), nil
}
