package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	issueops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// IssueOperations binds the operations of the issues to handlers that run on the server that
// current answers.
func IssueOperations(current func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(issueops.Tree, func(ctx context.Context, in *issueops.TreeInput) (*issueops.TreeAnswer, error) {
			answer, err := (&server{Server: current()}).issueTree(ctx, in)
			if err != nil {
				return nil, err
			}
			return &issueops.TreeAnswer{Body: answer}, nil
		}, routing.Hooks{}),
	}
}

func viewerOf(ctx context.Context, callers routing.Callers) (model.Actor, model.Viewer, error) {
	caller, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, model.Viewer{}, err
	}
	viewer, err := callers.Viewer(ctx)
	if err != nil {
		return model.Actor{}, model.Viewer{}, err
	}
	return caller.(model.Actor), viewer.(model.Viewer), nil
}

func requestOf(ctx context.Context, in *issueops.TreeInput) *http.Request {
	request, _ := routing.RequestOf(ctx)
	return (&http.Request{Method: http.MethodGet, URL: in.Address(), Header: request.Headers}).WithContext(ctx)
}

// unplacedBranch answers a branch that the tree of the issue does not hold. While a document owes its index, that can be
// a block of its newest version, and only the index tells it from a block that no version holds.
func unplacedBranch(ctx context.Context, q store.Queryer, who model.Actor, key, branch string) error {
	block, owed, err := refs.OwedBlockNode(ctx, q, who, branch)
	if err != nil {
		return err
	}
	if owed && block.Seen && !block.Retired && block.Node.IssueKey != nil && *block.Node.IssueKey == key {
		return core.BlockIndexOwed(ctx, block.Node.Document, block.Node.Ref, block.Version)
	}
	return core.Errorf(apicode.NotFound, "no visible branch of this issue")
}

func (s *server) issueTree(ctx context.Context, in *issueops.TreeInput) (displaymodel.IssueTreeRead, error) {
	none := displaymodel.IssueTreeRead{}
	if _, err := s.ReadyPool(); err != nil {
		return none, err
	}
	who, viewer, err := viewerOf(ctx, in.Callers())
	if err != nil {
		return none, err
	}
	sent := in.Address().Query()
	if sent.Has("session") {
		return none, core.Errorf(apicode.InvalidQuery, "unknown issue tree query parameter %q", "session")
	}
	for _, name := range []string{"branch", "kind", "cursor", "comments_before"} {
		if sent.Has(name) && sent.Get(name) == "" {
			return none, core.Errorf(apicode.InvalidQuery, "%s is a nonempty value given once", name)
		}
	}
	asked, err := apiissues.ParseIssueTreeQuery(in.TreeQuery, who, apiissues.TreeProjectScope(ctx))
	if err != nil {
		return none, err
	}
	key := in.Key
	if err := s.RefuseMissingIssueOnPool(ctx, key); errors.Is(err, pgx.ErrNoRows) {
		return none, core.Errorf(apicode.IssueNotFound, "issue not found")
	} else if err != nil {
		return none, err
	}
	request := requestOf(ctx, in)
	trees := texttrees.Wanted(request)
	if asked.Kind == "issue" {
		return (&apiissues.Server{Server: s.Server}).IssueChildBranch(ctx, who, key, asked, trees)
	}
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	source := issuetree.NewStoreSource(tx, key, who, viewer)
	if asked.View == "plan" {
		return (&apiissues.Server{Server: s.Server}).IssuePlan(ctx, key, source, asked, tx, trees)
	}
	if asked.View == requestkit.ConversationView {
		return s.issueConversationPage(request, tx, key, source, asked)
	}
	position := issuetree.Position{Kind: "issue", ID: key}
	if asked.Branch != "" && asked.Branch != key {
		position, err = source.ResolveBranch(ctx, asked.Branch)
		if err != nil {
			return none, err
		}
		if position.ID == "" {
			who.Viewer = &viewer
			return none, unplacedBranch(ctx, tx, who, key, asked.Branch)
		}
	}
	before := in.CommentsBefore
	if c := asked.Cursor; c != nil {
		if c.Issue != key || !c.MatchesBranch(position.ID) {
			return none, core.Errorf(apicode.InvalidQuery, "cursor does not match this branch")
		}
		position.After = c.Source
		if c.SourceArtifact != "" {
			if position.Kind != "issue" || position.ID != key {
				return none, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
			}
			var found bool
			position.After, found, err = source.ResolveArtifactOrder(ctx, c.SourceArtifact)
			if err != nil {
				return none, err
			}
			if !found {
				return none, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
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
			window, err = source.LoadCommentWindow(ctx)
			if err != nil {
				return none, err
			}
		} else {
			window = asked.Cursor.Window
		}
		if !apiissues.ValidCommentWindow(window, asked.Before) {
			return none, core.Errorf(apicode.InvalidQuery, "the comment window does not match this request")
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
			return none, err
		}
		root = &displaymodel.IssueTreeNode{Kind: "issue", ID: key, Supertag: "issue", Role: "tree", Text: title, State: "live", Visibility: "project", Author: []model.Actor{}, Attributes: map[string]string{}}
		answer.Documents, answer.DocumentNodes, err = source.Documents(ctx)
		if err != nil {
			return none, err
		}
	}
	answer.IndexOwed, err = source.IndexOwed(ctx, position)
	if err != nil {
		return none, err
	}
	pageSource := &apiissues.IssueTreeTextSource{Rows: source, Query: tx, Trees: trees}
	answer, err = issuetree.Page(ctx, pageSource, position, root, answer, cursor, issuetree.MaxChildren)
	if errors.Is(err, issuetree.ErrNodeTooLarge) {
		err = core.Errorf(apicode.TreeNodeTooLarge, "a tree node cannot fit on a page")
	}
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := core.Errorf(apicode.BlockIndexOwed, "the tree's document order is still being indexed")
		refusal.RetryAfter = core.BlockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		return none, err
	}
	return answer, nil
}
