package conversations

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/threadpage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const commentThreadsV2Route = http.MethodGet + " /api/v2/issues/{key}/comment-threads"

var threadLogLimitText = fmt.Sprintf("limit 1 to %d (default %d) and offset;", core.ThreadList.Max, core.ThreadList.Default)

type commentThreadsV2Query struct {
	threadpage.LogQuery
	Artifact string `query:"artifact"`
	Person   string `query:"person" enum:"in,none"`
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
	generation := s.ListAnswerGeneration()
	seen := func(tx pgx.Tx) error {
		_, err := access.SeenIssueV2(r.Context(), tx, r)
		return err
	}
	basis, err := conversationkit.Of(s.Server).ReadCommentListBasis(r.Context(), core.IssueOwner(key))
	if err == nil && !basis.OwnerHeld {
		err = legionkit.Of(s.Server).InReadSnapshot(r.Context(), seen)
	}
	if err == nil {
		err = page.RequireReached(threadpage.Selected{}, func(first threadpage.Page) (threadpage.Selected, error) {
			return conversationkit.Of(s.Server).SelectCommentThreads(r.Context(), s.Deps.Store.Pool, key, "", first)
		})
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	etag := s.issueCommentsV2ETag(who, key, artifact, basis, commentThreadsPageText(page), trees)
	conversationkit.Of(s.Server).AnswerCommentListV2(w, r, generation, commentThreadsV2Route, key, etag, basis, func() (any, error) {
		var selected threadpage.Selected
		var comments []model.Comment
		err := legionkit.Of(s.Server).InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
			if err := seen(tx); err != nil {
				return err
			}
			var err error
			selected, err = conversationkit.Of(s.Server).SelectCommentThreads(r.Context(), tx, key, artifact, page)
			if err != nil {
				return err
			}
			comments, err = conversationkit.Of(s.Server).ReadCommentThreads(r.Context(), tx, who, key, artifact, selected)
			return err
		})
		if err != nil {
			return nil, err
		}
		items := make([]commentThreadLogItemV2, len(selected.Positions))
		for index, thread := range conversationkit.Of(s.Server).ShapeCommentThreads(r.Context(), selected, comments, trees) {
			items[index] = commentThreadLogItemV2{commentThreadV2: commentThreadOf(thread), LastActivityAt: selected.Positions[index].Activity()}
		}
		return core.NewPage(items, selected.Total, query.PageQuery), nil
	})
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
	var selected threadpage.Selected
	var rows messageThreadRows
	err = legionkit.Of(s.Server).InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, err := access.SeenIssueV2(r.Context(), tx, r)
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
		s.WriteHandlerError(w, r, err)
		return
	}
	reads := s.shapeMessageThreads(r.Context(), rows, texttrees.Wanted(r))
	items := make([]messageThreadLogItemV2, len(reads))
	for index, read := range reads {
		items[index] = messageThreadLogItemV2{messageThreadV2: messageThreadOf(read), LastActivityAt: selected.Positions[index].Activity()}
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(items, selected.Total, query.PageQuery))
}
