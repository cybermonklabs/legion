package conversationkit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type commentThreadRow struct {
	CommentRead    `dispatch:"private"`
	LastActivityAt string `json:"last_activity_at"`
}

type CommentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

var commentThreadsWith = `
 with threads as (
  select coalesce(reply_to, id) as id, max(created_at) as last_activity_at
  from comments
  where issue_key = $1 and ask_id is null
  group by coalesce(reply_to, id)
  having bool_or(reply_to is null)
   and ($2 = '' or bool_or(` + threadpage.AuthorMatches("author") + `))
   and ($9 = '' or bool_or(reply_to is null and anchor->>'artifact_id' = $9))
   and ($10 = '' or ($10 = 'in') = coalesce(bool_or(author->>'kind' = 'user' or
    (reply_to is null and anchor is not null) or replies_to_quote is not null or
    (select true from item_person_mentions named where named.comment_id = comments.id limit 1) is not null or
    (reply_to is null and (select true from user_threads inbox where inbox.thread_id = comments.id and inbox.kind = 'comment' limit 1) is not null)), false))
   and ($10 = '' or not bool_or(reply_to is null and anchor is null and author->>'kind' = 'session' and author->>'id' = $11))
 )`

// Historical replies can point to other replies. Walk only the descendants
// of this artifact page's selected roots, without changing unscoped pages.
const scopedCommentThreadRows = `
 with recursive thread_ids as (
  select id from comments where id = any($1::uuid[]) and issue_key = $2 and ask_id is null
  union all
  select c.id from comments c join thread_ids parent on c.reply_to = parent.id
  where c.issue_key = $2 and c.ask_id is null
 )
 select ` + inboxsql.CommentColumns + `
 from comments where id in (select id from thread_ids) order by created_at, id`

var commentThreadPageQuery = commentThreadsWith + threadpage.Select

func (s *Server) ReadCommentThreadPage(ctx context.Context, who model.Actor, key, artifact string, page threadpage.Page, trees bool) (CommentThreadPage, error) {
	pool := s.Deps.Store.Pool
	selected, err := s.SelectCommentThreads(ctx, pool, key, artifact, page)
	if err != nil {
		return CommentThreadPage{}, err
	}
	comments, err := s.ReadCommentThreads(ctx, pool, who, key, artifact, selected)
	if err != nil {
		return CommentThreadPage{}, err
	}
	threads := s.ShapeCommentThreads(ctx, selected, comments, trees)
	result := CommentThreadPage{Threads: make([]commentThreadRow, len(threads))}
	result.Before, result.Remaining = selected.Older()
	for i, thread := range threads {
		result.Threads[i] = commentThreadRow{CommentRead: thread, LastActivityAt: selected.Positions[i].Activity()}
	}
	return result, nil
}

// PageFor is page with the author that the viewer of ctx asks for by it (core.AuthorAsked).
func (s *Server) PageFor(ctx context.Context, page threadpage.Page) (threadpage.Page, error) {
	if page.Author == "" {
		return page, nil
	}
	viewer, err := s.RequestViewer(ctx)
	page.Author = core.AuthorAsked(viewer, page.Author)
	return page, err
}

// SelectCommentThreads selects a page of the comment threads of an issue, or of those whose first
// comment is anchored in artifact where it names one.
func (s *Server) SelectCommentThreads(ctx context.Context, q core.Queryer, key, artifact string, page threadpage.Page) (threadpage.Selected, error) {
	page, err := s.PageFor(ctx, page)
	if err != nil {
		return threadpage.Selected{}, err
	}
	return threadpage.Read(ctx, q, commentThreadPageQuery, append(page.CommentArgs(key, artifact), core.LegionDaemonSessionOf(key))...)
}

// ReadCommentThreads reads the comments of the threads that SelectCommentThreads selected for the
// same issue and artifact, oldest first.
func (s *Server) ReadCommentThreads(ctx context.Context, q core.Queryer, who model.Actor, key, artifact string, selected threadpage.Selected) ([]model.Comment, error) {
	if len(selected.Positions) == 0 {
		return nil, nil
	}
	statement := `select ` + inboxsql.CommentColumns + `
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`
	if artifact != "" {
		statement = scopedCommentThreadRows
	}
	rows, err := q.Query(ctx, statement, selected.IDs(), key)
	if err != nil {
		return nil, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return ScanComment(row) })
	if err != nil {
		return nil, err
	}
	return s.hydrateCommentReads(ctx, q, core.EveryReader, who, comments)
}

// ShapeCommentThreads joins what ReadCommentThreads read to the selected threads, in their order. It
// can read stored trees on the pool, so its caller holds no other connection.
func (s *Server) ShapeCommentThreads(ctx context.Context, selected threadpage.Selected, comments []model.Comment, trees bool) []CommentRead {
	threads := make([]CommentRead, len(selected.Positions))
	indexes := make(map[string]int, len(selected.Positions))
	for i, pos := range selected.Positions {
		indexes[pos.ID] = i
		threads[i].Replies = []displaymodel.ShapedComment{}
	}
	parents := make(map[string]string)
	for _, comment := range comments {
		if comment.ReplyTo != nil {
			parents[comment.ID] = *comment.ReplyTo
		}
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(comments, reader)
	reader.Resolve()
	for _, read := range reads {
		if read.ReplyTo == nil {
			threads[indexes[read.ID]].Comment = read
		} else {
			index, ok := indexes[*read.ReplyTo]
			if !ok {
				ancestor := *read.ReplyTo
				for ancestor != "" && !ok {
					ancestor = parents[ancestor]
					index, ok = indexes[ancestor]
				}
				if !ok {
					continue
				}
			}
			indexes[read.ID] = index
			thread := &threads[index]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return threads
}
