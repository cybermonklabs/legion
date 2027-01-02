package conversations

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const postVisibility = `(select arg from post_visibility)`

var readableCommentsQuery = `
	with post_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + inboxsql.CommentColumns + `, ` + refs.WordsRevisionSQL(refs.ItemComment, "comments.id") + `, ` + postVisibility + `
	from comments
	where comments.id = any($1::uuid[])
		and (` + access.EveryRowSeen(postVisibility) + ` or ` + access.PostClause("comments", postVisibility) + `)
		and ` + refs.DirectPostPartySQL("comments", "$3", "$4")

var repliesWithRevisionsQuery = `
	select below.*, ` + refs.WordsRevisionSQL(refs.ItemComment, "below.id::uuid") + `
	from (` + commentThreadRepliesQuery + `) below
	where below.issue_key is not null or below.artifact_id is not null or ` + access.EveryRowSeen("$2") + `
		or ` + access.DirectPostClause("below.id::uuid", "$2") + `
	order by below.created_at, below.id`

type commentThreadRows struct {
	comments  []model.Comment
	revisions []string
	replies   []int
	viewer    []byte
}

func (s *Server) readCommentPosts(ctx context.Context, q core.Queryer, who model.Actor, ids []string, parts PostParts) (map[string]PostRead, error) {
	rows, err := readReadableComments(ctx, q, who, ids)
	if err != nil || len(rows.comments) == 0 {
		return nil, err
	}
	roots := len(rows.comments)
	if parts.Replies {
		if err := rows.readReplies(ctx, q); err != nil {
			return nil, err
		}
	}
	var sides pgx.Batch
	applySides, err := conversationkit.QueueCommentSideTables(ctx, &sides, who, &who, rows.comments)
	if err != nil {
		return nil, err
	}
	leaveOut := rows.queueAtTheCut(ctx, &sides, ids, roots, parts)
	if err := q.SendBatch(ctx, &sides).Close(); err != nil {
		return nil, fmt.Errorf("read the parts of %d comments: %w", len(rows.comments), err)
	}
	applySides()
	reader := s.ReadDisplayTrees(ctx, parts.Trees)
	shaped := texttrees.ShapedComments(rows.comments, reader)
	resolveTreesOn(q, reader)
	items := make([]displaymodel.CommentItem, len(shaped))
	for index, comment := range shaped {
		items[index] = displaymodel.NewCommentItem(comment, rows.revisions[index])
		if parts.Deliveries {
			items[index].Deliveries = displaymodel.DeliveriesOf(comment.ID, comment.Deliveries)
		}
	}
	leaveOut(items)
	posts := make(map[string]PostRead, roots)
	below := items[roots:]
	for index, item := range items[:roots] {
		post := PostRead{CommentItem: item}
		if parts.Replies {
			count := rows.replies[index]
			post.Replies, below = below[:count:count], below[count:]
		}
		posts[item.ID] = post
	}
	return posts, nil
}

func readReadableComments(ctx context.Context, q core.Queryer, who model.Actor, ids []string) (*commentThreadRows, error) {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	person, session := refs.DirectPostReader(who)
	found, err := q.Query(ctx, readableCommentsQuery, ids, credential, person, session)
	if err != nil {
		return nil, fmt.Errorf("read %d comments: %w", len(ids), err)
	}
	rows := &commentThreadRows{}
	if err := rows.scan(found, &rows.viewer); err != nil {
		return nil, fmt.Errorf("read %d comments: %w", len(ids), err)
	}
	return rows, access.KeepArgument(ctx, rows.viewer)
}

func (rows *commentThreadRows) readReplies(ctx context.Context, q core.Queryer) error {
	roots := rows.comments
	rows.replies = make([]int, len(roots))
	var batch pgx.Batch
	for index, root := range roots {
		batch.Queue(repliesWithRevisionsQuery, root.ID, json.RawMessage(rows.viewer)).Query(func(found pgx.Rows) error {
			before := len(rows.comments)
			err := rows.scan(found)
			rows.replies[index] = len(rows.comments) - before
			return err
		})
	}
	if err := q.SendBatch(ctx, &batch).Close(); err != nil {
		return fmt.Errorf("read the replies to %d comments: %w", len(roots), err)
	}
	return nil
}

func (rows *commentThreadRows) scan(found pgx.Rows, extra ...any) error {
	defer found.Close()
	for found.Next() {
		var revision string
		comment, err := conversationkit.ScanComment(found, append([]any{&revision}, extra...)...)
		if err != nil {
			return err
		}
		rows.comments = append(rows.comments, comment)
		rows.revisions = append(rows.revisions, revision)
	}
	return found.Err()
}
