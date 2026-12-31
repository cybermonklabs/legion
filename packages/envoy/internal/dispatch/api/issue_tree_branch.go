package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) getIssueTreeV2(w http.ResponseWriter, r *http.Request) {
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	who, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	query := core.V2Query[apiissues.IssueTreeQuery](r)
	decoded, _ := core.DecodedV2(r)
	if _, present := decoded.Values["session"]; present {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "unknown issue tree query parameter %q", "session"))
		return
	}
	for _, name := range []string{"branch", "kind", "cursor", "comments_before"} {
		if values := decoded.Values[name]; len(values) != 0 && values[0] == "" {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "%s is a nonempty value given once", name))
			return
		}
	}
	asked, err := apiissues.ParseIssueTreeQuery(query, who, apiissues.TreeProjectScope(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if err := s.RefuseMissingIssueOnPool(r.Context(), key); errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "issue not found"))
		return
	} else if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if asked.Kind == "issue" {
		(&apiissues.Server{Server: s.Server}).WriteIssueChildBranch(w, r, who, key, asked)
		return
	}
	ctx := r.Context()
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	answer, _, err := texttrees.PrepareDisplayResponse(ctx, func(attempt context.Context, _ pmdoc.Schema) (displaymodel.IssueTreeRead, error) {
		source := issuetree.NewStoreSource(tx, key, who, viewer)
		if asked.View == "plan" {
			return (&apiissues.Server{Server: s.Server}).IssuePlanPage(r.WithContext(attempt), source, key, asked, tx)
		}
		if asked.View == conversationView {
			return s.issueConversationPage(r.WithContext(attempt), tx, key, source, asked)
		}
		return s.issueTreePage(attempt, source, tx, key, query, asked, texttrees.Wanted(r))
	})
	if asked.View != "plan" && errors.Is(err, issuetree.ErrNodeTooLarge) {
		err = core.Errorf(apicode.TreeNodeTooLarge, "a tree node cannot fit on a page")
	}
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := core.Errorf(apicode.BlockIndexOwed, "the tree's document order is still being indexed")
		if asked.View == "plan" {
			refusal = core.Errorf(apicode.BlockIndexOwed, "the Plan's document order is still being indexed")
		}
		refusal.RetryAfter = core.BlockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issueTreePage(ctx context.Context, source *issuetree.StoreSource, tx store.Queryer, key string, query apiissues.IssueTreeQuery, asked apiissues.TreeQuery, trees bool) (displaymodel.IssueTreeRead, error) {
	position := issuetree.Position{Kind: "issue", ID: key}
	if asked.Branch != "" && asked.Branch != key {
		var err error
		position, err = source.ResolveBranch(ctx, asked.Branch)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		if position.ID == "" {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.NotFound, "no visible branch of this issue")
		}
	}
	before := query.CommentsBefore
	if c := asked.Cursor; c != nil {
		if c.Issue != key || !c.MatchesBranch(position.ID) {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "cursor does not match this branch")
		}
		position.After = c.Source
		if c.SourceArtifact != "" {
			if position.Kind != "issue" || position.ID != key {
				return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
			}
			var found bool
			var err error
			position.After, found, err = source.ResolveArtifactOrder(ctx, c.SourceArtifact)
			if err != nil {
				return displaymodel.IssueTreeRead{}, err
			}
			if !found {
				return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
			}
		}
	}
	if asked.Before != nil {
		source.Before(asked.Before.MadeAt, asked.Before.Id)
	}
	answer := displaymodel.IssueTreeRead{Issue: key, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}}
	var window *issuetree.CommentWindow
	if position.Kind == "issue" && position.ID == key {
		if asked.Cursor == nil {
			var err error
			window, err = source.LoadCommentWindow(ctx)
			if err != nil {
				return displaymodel.IssueTreeRead{}, err
			}
		} else {
			window = asked.Cursor.Window
		}
		if !apiissues.ValidCommentWindow(window, asked.Before) {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the comment window does not match this request")
		}
		source.UseCommentWindow(window)
	}
	cursor := func(p issuetree.Position) *string {
		c := apiissues.TreeCursor{Issue: key, Branch: p.ID, Reader: asked.Reader, Source: p.After}
		if p.Kind == "issue" && p.ID == key {
			c.Before, c.Window = before, window
			return c.Encode(source.ArtifactOrderID)
		}
		return c.Encode(nil)
	}
	if window != nil && window.HasOlder {
		value := window.Oldest.MadeAt.UTC().Format(threadpage.ActivityTime) + "," + window.Oldest.ID
		answer.CommentsBefore = &value
	}
	var root *displaymodel.IssueTreeNode
	if asked.Branch == "" && asked.Cursor == nil && asked.Before == nil {
		var title string
		if err := tx.QueryRow(ctx, `select title from issues where key=$1`, key).Scan(&title); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		root = &displaymodel.IssueTreeNode{Kind: "issue", ID: key, Supertag: "issue", Role: "tree", Text: title, State: "live", Visibility: "project", Author: []model.Actor{}, Attributes: map[string]string{}}
		var err error
		answer.Documents, answer.DocumentNodes, err = source.Documents(ctx)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	pageSource := &apiissues.IssueTreeTextSource{Rows: source, Query: tx, Trees: trees}
	return issuetree.Page(ctx, pageSource, position, root, answer, cursor, issuetree.MaxChildren)
}
