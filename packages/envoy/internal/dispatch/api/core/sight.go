package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PriorityStatement is statement, which resolves priorities with refs.IssuePriorityTerms, as the reader of ctx is sent it: word
// for word while nothing can be hidden from them, so that read keeps its plan, and else as refs.ReadPastHiddenParents gives it.
func PriorityStatement(ctx context.Context, statement string) string {
	if !ViewerHidesRows(ctx) {
		return statement
	}
	return refs.ReadPastHiddenParents(statement)
}

func SpecFormAnswerFor(ctx context.Context, q store.Queryer, read string, root *string, findings []displaymodel.SpecFormFinding, list displaymodel.SpecFormList) (*string, []displaymodel.SpecFormFinding, displaymodel.SpecFormList, error) {
	return specFormHeldFrom(ctx, q, read, root, findings, list, "you")
}

func specFormHeldFrom(ctx context.Context, q store.Queryer, read string, root *string, findings []displaymodel.SpecFormFinding, list displaymodel.SpecFormList, reader string) (*string, []displaymodel.SpecFormFinding, displaymodel.SpecFormList, error) {
	if !ViewerHidesRows(ctx) {
		return root, findings, list, nil
	}
	var named []string
	if root != nil && *root != "" {
		named = append(named, *root)
	}
	for _, term := range list.Terms {
		named = append(named, term.Issue)
	}
	for _, unread := range list.Unread {
		named = append(named, unread.Issue)
	}
	for _, finding := range findings {
		if finding.Issue != "" {
			named = append(named, finding.Issue)
		}
	}
	hidden, err := HiddenIssueKeys(ctx, q, named)
	if err != nil {
		return nil, nil, displaymodel.SpecFormList{}, err
	}
	if root != nil && hidden[*root] {
		root = nil
	}
	list.Terms = slices.DeleteFunc(slices.Clone(list.Terms), func(term displaymodel.SpecFormTerm) bool { return hidden[term.Issue] })
	list.Unread = slices.DeleteFunc(slices.Clone(list.Unread), func(unread displaymodel.SpecFormUnread) bool { return hidden[unread.Issue] })
	findings = slices.Clone(findings)
	for index, finding := range findings {
		if hidden[finding.Issue] {
			findings[index].Finding = finding.WithheldFrom(reader)
		}
	}
	var ids []string
	for _, finding := range findings {
		if finding.ArtifactID != read && !slices.Contains(ids, finding.ArtifactID) {
			ids = append(ids, finding.ArtifactID)
		}
	}
	if len(ids) == 0 {
		return root, findings, list, nil
	}
	defer AuthTimeOf(ctx).Span()()
	viewer, _ := ViewerFrom(ctx)
	rows, err := q.Query(ctx, `select a.id::text from artifacts a where a.id::text = any($1) and `+access.DocumentClause("a", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, displaymodel.SpecFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, displaymodel.SpecFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	return root, slices.DeleteFunc(findings, func(finding displaymodel.SpecFormFinding) bool {
		return finding.ArtifactID != read && !slices.Contains(visible, finding.ArtifactID)
	}), list, nil
}

// WithheldIssueKeys tells which of keys an answer leaves out: the ones the request's viewer does not
// see, and every key where that read fails.
func WithheldIssueKeys(ctx context.Context, q store.Queryer, keys []string) func(string) bool {
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue keys from an answer", "route", RouteName(ctx), "error", err)
	}
	return func(key string) bool { return err != nil || hidden[key] }
}

func DirectPostIDs(ctx context.Context, q store.Queryer, ids []string) (map[string]bool, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select c.id::text from comments c
		where c.id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which references are direct posts: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which references are direct posts: %w", err)
	}
	direct := make(map[string]bool, len(found))
	for _, id := range found {
		direct[id] = true
	}
	return direct, nil
}

func (s *Server) RequestViewerOf(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if lazy, carried := r.Context().Value(RequestViewerKey{}).(*LazyViewer); carried && lazy.Read.Load() {
		if lazy.Err != nil {
			return r, model.Viewer{}, false, ViewerReadRefusal(lazy.Err)
		}
		return r, lazy.Viewer, true, nil
	}
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return r, model.Viewer{}, false, nil
	}
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return r, model.Viewer{}, false, ErrNoAdmittedCaller
	}
	r = RequestWithViewer(r, actor)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		return r, model.Viewer{}, false, ViewerReadRefusal(err)
	}
	return r, viewer, true, nil
}

func (s *Server) HoldOpenViewer(message string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if err := FullMemberRefusal(message, viewer); resolved && err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), heldForFullMembersKey{}, message)))
	}
}

type heldForFullMembersKey struct{}

// CallerAfterWait reads ctx's caller again after a wait and repeats what HoldForFullMembers asked of them. It answers the
// context to go on with.
func (s *Server) CallerAfterWait(ctx context.Context) (context.Context, error) {
	ctx, viewer, err := s.readCallerAgain(ctx)
	if err == nil {
		err = heldMemberRefusal(ctx, viewer)
	}
	return ctx, err
}

// heldMemberRefusal is what HoldForFullMembers answers viewer on the route of ctx, and nil on a route that it does not hold.
func heldMemberRefusal(ctx context.Context, viewer model.Viewer) error {
	if message, held := ctx.Value(heldForFullMembersKey{}).(string); held {
		return FullMemberRefusal(message, viewer)
	}
	return nil
}

// ReadsRow reports whether the request's viewer may read the row that path names. While no project
// is private, a full member may, whether or not the row exists.
func (s *Server) ReadsRow(ctx context.Context, of routing.ProjectPath, path PathValues) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return err == nil, err
	}
	_, reads, err := ReadSightRow(asof.WithoutCut(ctx), s.Deps.Store.Pool, of, path, viewer)
	return reads, err
}
