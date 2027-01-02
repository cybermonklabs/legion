package conversations

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (h commentHandlers) list(ctx context.Context, in *comments.ListInput) (*comments.ListAnswer, error) {
	page, err := comments.ListPaging.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	s := h.server()
	request, _ := routing.RequestOf(ctx)
	if _, atCut := asof.CutFrom(ctx); atCut {
		httpanswer.DeclareReadBound(request.Writer(), commentsAtCutReadBound)
	}
	parts := PostParts{
		Trees: request.Headers.Get(texttrees.Header) == "1", Deliveries: slices.Contains(in.Include, "deliveries"), At: asof.ElementsOf("/items"),
	}
	answer := &comments.ListAnswer{ContentType: "application/json"}
	err = s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		answer.Body, err = s.commentsOfIssue(ctx, tx, in.Issue, page, parts)
		return err
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// commentsOfIssue reads one page of an issue's comments. What the caller sees is read on q too, so that q as one snapshot gives no
// comment of an issue that the caller lost before it. The page is a comments.CommentList, or the JSON of one.
func (s *Server) commentsOfIssue(ctx context.Context, q pgx.Tx, issue string, page resource.PlacePage, parts PostParts) (any, error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return nil, core.ViewerReadRefusal(err)
	}
	held := false
	if project, _ := contracts.IssueProject(issue); viewer.Reads(project) {
		if held, err = core.IssueHeld(ctx, q, issue); err != nil {
			return nil, err
		}
	}
	if !held {
		return nil, core.IssueNotFoundV2(issue)
	}
	rows, total, err := listIssueComments(ctx, q, issue, page)
	if err != nil {
		return nil, err
	}
	rows, next := keyset.Cut(page.Page, rows, placeOfListed)
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.id
	}
	if kept, err := s.keptPage(ctx, q, core.IssueOwner(issue), ids, parts, total, next); err != nil || kept != nil {
		return kept, err
	}
	posts, err := s.ReadPosts(ctx, q, ids, parts)
	if err != nil {
		return nil, err
	}
	list := comments.CommentList{List: dispatchwire.List[displaymodel.CommentItem]{Items: make([]displaymodel.CommentItem, len(posts)), Total: total, Next: next}}
	for index, post := range posts {
		list.Items[index] = post.CommentItem
	}
	return list, nil
}
