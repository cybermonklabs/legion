package conversations

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const commentThreadsV2Route = http.MethodGet + " /api/v2/issues/{key}/comment-threads"

var threadLogLimitText = fmt.Sprintf("limit 1 to %d (default %d) and offset;", core.ThreadList.Max, core.ThreadList.Default)

type commentThreadsV2Query struct {
	threadpage.LogQuery
	Artifact string `query:"artifact"`
	Person   string `query:"person" enum:"in"`
}

type commentThreadLogItemV2 struct {
	commentThreadV2
	LastActivityAt string `json:"last_activity_at"`
}

type messageThreadsV2Query struct {
	threadpage.LogQuery
	Person string `query:"person" enum:"in,none"`
}

type messageThreadLogItemV2 struct {
	messageThreadV2
	LastActivityAt string `json:"last_activity_at"`
}

func (s *Server) listIssueCommentThreadsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := core.V2Query[commentThreadsV2Query](r)
	artifact := strings.TrimSpace(query.Artifact)
	page, err := query.Page()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page.Person = query.Person
	s.AnswerCommentListV2(w, r, commentThreadsV2Route, key, func(r *http.Request, schema pmdoc.Schema) (core.CommentListV2, error) {
		return s.commentThreadListV2(r, who, key, artifact, page, query.PageQuery, schema)
	})
}

func (s *Server) commentThreadListV2(r *http.Request, who model.Actor, key, artifact string, page threadpage.Page, query core.PageQuery, schema pmdoc.Schema) (core.CommentListV2, error) {
	basis, err := s.ReadCommentListBasis(r.Context(), core.IssueOwner(key))
	if err != nil {
		return core.CommentListV2{}, err
	}
	if !basis.OwnerHeld {
		return core.CommentListV2{}, core.IssueNotFoundV2(key)
	}
	err = page.RequireReached(threadpage.Selected{}, func(first threadpage.Page) (threadpage.Selected, error) {
		return s.SelectCommentThreads(r.Context(), s.Deps.Store.Pool, key, "", first)
	})
	if err != nil {
		return core.CommentListV2{}, err
	}
	trees := texttrees.Wanted(r)
	etag := s.issueCommentsV2ETag(who, key, artifact, basis, commentThreadsPageText(page), trees, schema)
	return core.CommentListV2{Etag: etag, Basis: basis, Read: func() (any, error) {
		var selected threadpage.Selected
		var comments []model.Comment
		err := s.InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
			if _, err := core.SeenIssueV2(r.Context(), tx, r); err != nil {
				return err
			}
			var err error
			selected, err = s.SelectCommentThreads(r.Context(), tx, key, artifact, page)
			if err != nil {
				return err
			}
			comments, err = s.ReadCommentThreads(r.Context(), tx, who, key, artifact, selected)
			return err
		})
		if err != nil {
			return nil, err
		}
		items := make([]commentThreadLogItemV2, len(selected.Positions))
		for index, thread := range s.ShapeCommentThreads(r.Context(), selected, comments, trees) {
			items[index] = commentThreadLogItemV2{commentThreadV2: commentThreadOf(thread), LastActivityAt: selected.Positions[index].Activity()}
		}
		return core.NewPage(items, selected.Total, query), nil
	}}, nil
}

func commentThreadsPageText(page threadpage.Page) string {
	position := func(at *threadpage.Position) string {
		if at == nil {
			return ""
		}
		return at.Cursor()
	}
	return fmt.Sprintf("limit=%d\noffset=%d\nafter=%s\nbefore=%s\nauthor=%q\nperson=%s",
		page.Limit, page.Offset, position(page.After), position(page.Before), page.Author, page.Person)
}

func (s *Server) listIssueMessageThreadsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[messageThreadsV2Query](r)
	page, err := query.Page()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page.Person = query.Person
	answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (core.Page[messageThreadLogItemV2], error) {
		return s.messageThreadListV2(r.WithContext(ctx), key, page, query.PageQuery)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) messageThreadListV2(r *http.Request, key string, page threadpage.Page, query core.PageQuery) (core.Page[messageThreadLogItemV2], error) {
	var selected threadpage.Selected
	var rows messageThreadRows
	err := s.InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, err := core.SeenIssueV2(r.Context(), tx, r)
		if err != nil {
			return err
		}
		selected, err = s.selectMessageThreads(ctx, tx, key, page)
		if err != nil {
			return err
		}
		err = page.RequireReached(selected, func(first threadpage.Page) (threadpage.Selected, error) {
			return s.selectMessageThreads(ctx, tx, key, first)
		})
		if err != nil {
			return err
		}
		rows, err = s.readSelectedMessageThreads(ctx, tx, s.RequestReader(r), selected)
		return err
	})
	if err != nil {
		return core.Page[messageThreadLogItemV2]{}, err
	}
	reads := s.shapeMessageThreads(r.Context(), rows, texttrees.Wanted(r))
	items := make([]messageThreadLogItemV2, len(reads))
	for index, read := range reads {
		items[index] = messageThreadLogItemV2{messageThreadV2: messageThreadOf(read), LastActivityAt: selected.Positions[index].Activity()}
	}
	return core.NewPage(items, selected.Total, query), nil
}
