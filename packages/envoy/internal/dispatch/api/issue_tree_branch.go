package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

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
	reader := who
	reader.Viewer = &viewer
	trees := texttrees.Wanted(r)
	if asked.Kind == "issue" {
		(&apiissues.Server{Server: s.Server}).WriteIssueChildBranch(w, r, who, key, asked, s.childIssueLenses(reader, trees))
		return
	}
	ctx := r.Context()
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	source := issuetree.NewStoreSource(tx, key, who, viewer)
	if asked.View == "plan" {
		(&apiissues.Server{Server: s.Server}).WriteIssuePlan(w, r, key, source, asked, tx)
		return
	}
	if asked.View == requestkit.ConversationView {
		s.writeIssueConversation(w, r, tx, key, source, asked)
		return
	}
	position := issuetree.Position{Kind: "issue", ID: key}
	if asked.Branch != "" && asked.Branch != key {
		position, err = source.ResolveBranch(ctx, asked.Branch)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if position.ID == "" {
			who.Viewer = &viewer
			s.WriteHandlerError(w, r, unplacedBranch(ctx, tx, who, key, asked.Branch))
			return
		}
	}
	before := query.CommentsBefore
	if c := asked.Cursor; c != nil {
		if c.Issue != key || !c.MatchesBranch(position.ID) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "cursor does not match this branch"))
			return
		}
		position.After = c.Source
		if c.SourceArtifact != "" {
			if position.Kind != "issue" || position.ID != key {
				s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again"))
				return
			}
			var found bool
			position.After, found, err = source.ResolveArtifactOrder(ctx, c.SourceArtifact)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !found {
				s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again"))
				return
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
				s.WriteHandlerError(w, r, err)
				return
			}
		} else {
			window = asked.Cursor.Window
		}
		if !apiissues.ValidCommentWindow(window, asked.Before) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "the comment window does not match this request"))
			return
		}
		source.UseCommentWindow(window)
	}
	lensStart, lensNext, issueLensed := 0, 0, false
	if c := asked.Cursor; c != nil && position.Kind == "issue" && position.ID == key {
		lensStart, issueLensed = c.Lenses, c.Lenses > 0
	}
	cursor := func(p issuetree.Position) *string {
		c := apiissues.TreeCursor{Issue: key, Branch: p.ID, Reader: asked.Reader, Source: p.After}
		if p.Kind == "issue" && p.ID == key {
			c.Before, c.Window, c.Lenses = before, window, lensNext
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
		if err := tx.QueryRow(ctx, `select title, `+issuetree.HoldsLensSQL(`'`+graphstore.KindIssue+`'`, `$1`)+` from issues where key=$1`, key).Scan(&title, &issueLensed); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		root = &displaymodel.IssueTreeNode{Kind: "issue", ID: key, Supertag: "issue", Role: "tree", Text: title, State: "live", Visibility: "project", Author: []model.Actor{}, Attributes: map[string]string{}}
		answer.Documents, answer.DocumentNodes, err = source.Documents(ctx)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	answer.IndexOwed, err = source.IndexOwed(ctx, position)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	recorded := &recordedRows{Rows: source}
	pageSource := &apiissues.IssueTreeTextSource{Rows: recorded, Query: tx, Trees: trees}
	walked, err := issuetree.Page(ctx, pageSource, position, root, answer, cursor, issuetree.MaxChildren)
	issue := refs.Target{Kind: graphstore.KindIssue, ID: key}
	var lensOn map[refs.Target]string
	var readingOn []refs.Target
	if err == nil {
		lensOn, readingOn = recorded.targets(key, walked.Nodes)
		if issueLensed {
			lensOn[issue] = issuetree.ConversationAddress(key, graphstore.KindIssue, key)
		}
	}
	if err == nil && (len(lensOn) > 0 || len(readingOn) > 0) {
		var reasoning treeReasoning
		reasoning, err = readTreeReasoning(ctx, tx, reader, lensOn, readingOn, trees)
		if err == nil && !reasoning.empty() {
			shaped := s.ReadDisplayTrees(ctx, trees)
			reasoning.shape(shaped)
			shaped.Resolve()
			maxBytes := issuetree.MaxBytes
			var lensCursor *string
			answer.Lenses, lensNext, err = issueLensPage(reasoning.lenses[issue], lensStart, issuetree.MaxBytes/4)
			if lensNext > 0 {
				lensCursor = cursor(issuetree.Position{Kind: "issue", ID: key, After: afterEveryTreeChild})
				maxBytes -= len(*lensCursor) + len(`""`)
			}
			recorded.replay, recorded.reasoning = true, reasoning
			if err == nil {
				walked, err = issuetree.PageWithin(ctx, pageSource, position, root, answer, cursor, issuetree.MaxChildren, maxBytes)
			}
			if err == nil && lensNext > 0 && walked.Cursor == nil {
				walked.Cursor = lensCursor
			}
		}
	}
	if errors.Is(err, issuetree.ErrNodeTooLarge) {
		err = core.Errorf(apicode.TreeNodeTooLarge, "a tree node cannot fit on a page")
	}
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := core.Errorf(apicode.BlockIndexOwed, "the tree's document order is still being indexed")
		refusal.RetryAfter = core.BlockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, walked)
}

const afterEveryTreeChild = "9"
