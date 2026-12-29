package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func hydrateCommentSides(ctx context.Context, q queryer, scopeFor *model.Actor, comments []model.Comment) (map[string]commentScopes, error) {
	statement, arguments := commentSidesQuery(ctx, scopeFor, comments)
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	sides, err := scanCommentSideTables(rows)
	if err != nil {
		return nil, err
	}
	scopes := applyCommentSides(comments, sides, scopeFor != nil)
	if err := loadCommentAttemptTimes(ctx, q, failedCommentAttempts(comments)); err != nil {
		return nil, err
	}
	return scopes, nil
}

func commentSidesQuery(ctx context.Context, scopeFor *model.Actor, comments []model.Comment) (string, []any) {
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	statement := inboxsql.CommentSideTablesAtCut
	arguments := []any{ids, mentionCut(ctx)}
	if scopeFor != nil {
		statement = scopedCommentSideTablesQuery
		arguments = append(arguments, refs.VisibilityArg(*scopeFor))
		arguments = append(arguments, refs.CommentScopeArgs(comments)...)
	}
	return statement, arguments
}

func queueCommentSides(ctx context.Context, b *pgx.Batch, scopeFor *model.Actor, comments []model.Comment) func() map[string]commentScopes {
	statement, arguments := commentSidesQuery(ctx, scopeFor, comments)
	var sides map[string]commentSideRows
	b.Queue(statement, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		sides, err = scanCommentSideTables(rows)
		return err
	})
	return func() map[string]commentScopes {
		return applyCommentSides(comments, sides, scopeFor != nil)
	}
}

func applyCommentSides(comments []model.Comment, sides map[string]commentSideRows, scoped bool) map[string]commentScopes {
	var scopes map[string]commentScopes
	if scoped {
		scopes = make(map[string]commentScopes, len(comments))
	}
	for index := range comments {
		comment := &comments[index]
		side := sides[comment.ID]
		comment.Mentions, comment.Deliveries = side.mentions, side.deliveries
		if comment.Mentions == nil {
			comment.Mentions = []model.Mention{}
		}
		if comment.Deliveries == nil {
			comment.Deliveries = []model.CommentDelivery{}
		}
		if scoped {
			comment.Scope = side.scopes.body
			if comment.ReplyBlock != nil {
				comment.ReplyBlock.Scope = side.scopes.block
			}
			scopes[comment.ID] = side.scopes
		}
	}
	return scopes
}

type commentScopes struct {
	body, block model.TextScope
	readerBound bool
}

const commentScopeRowColumns = `ids.id::text, null::text, null::integer, null::text, null::text, null::text, null::boolean, ` +
	`null::text, null::text, null::text, null::text, null::timestamptz, null::jsonb, null::timestamptz, null::text, ` +
	`null::timestamptz, null::text, null::boolean, null::text, null::boolean`

var scopedCommentSideTablesQuery = `
	select ` + inboxsql.CommentDeliveryColumns + `, false as mention, null::text as body_scope, null::text as block_scope, null::boolean as reader_bound
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + inboxsql.CommentMentionColumns + `, true, null::text, null::text, null::boolean
	from comment_mentions
	where comment_id = any($1::uuid[]) and ` + inboxsql.CommentMentionAtCut + `
	union all
	select ` + commentScopeRowColumns + `, null::boolean, ids.body_scope, ids.block_scope,
		` + refs.CommentScopesReaderBound("ids.id", "ids.replies_to_block") + `
	from ` + refs.CommentScopes(4, "$3") + ` ids
	order by comment_id, target, attempt
`

type commentSideRows struct {
	mentions   []model.Mention
	deliveries []model.CommentDelivery
	scopes     commentScopes
}

func scanCommentSideTables(rows pgx.Rows) (map[string]commentSideRows, error) {
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the comments' side tables: %w", err)
	}
	fields := rows.FieldDescriptions()
	named := func(name string) int {
		return slices.IndexFunc(fields, func(field pgconn.FieldDescription) bool { return field.Name == name })
	}
	kindColumn, bodyColumn, blockColumn, boundColumn := named("mention"), named("body_scope"), named("block_scope"), named("reader_bound")
	if kindColumn < 0 {
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("read comment side tables: no column is named mention")
	}
	var isMention pgtype.Bool
	kind := make([]any, len(fields))
	kind[kindColumn] = &isMention
	afterDelivery := make([]any, len(fields)-kindColumn)
	var commentID string
	var mention model.Mention
	mentioned := make([]any, len(fields))
	mentioned[0], mentioned[1], mentioned[3], mentioned[4] = &commentID, &mention.Target, &mention.Delivery, &mention.SessionID
	mentioned[11] = &mention.AddedAt
	var body, block *string
	var bound pgtype.Bool
	var scoped []any
	if bodyColumn >= 0 && blockColumn >= 0 {
		scoped = make([]any, len(fields))
		scoped[0], scoped[bodyColumn], scoped[blockColumn] = &commentID, &body, &block
		if boundColumn >= 0 {
			scoped[boundColumn] = &bound
		}
	}
	sides := make(map[string]commentSideRows)
	for rows.Next() {
		if err := rows.Scan(kind...); err != nil {
			return nil, err
		}
		switch {
		case !isMention.Valid:
			if scoped == nil {
				return nil, errors.New("read comment side tables: a row of scopes, and no column is named body_scope or block_scope")
			}
			commentID, body, block, bound = "", nil, nil, pgtype.Bool{}
			if err := rows.Scan(scoped...); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.scopes = commentScopes{body: model.ScopeNamed(body), block: model.ScopeNamed(block), readerBound: bound.Bool}
			sides[commentID] = side
		case isMention.Bool:
			commentID, mention = "", model.Mention{}
			if err := rows.Scan(mentioned...); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.mentions = append(side.mentions, mention)
			sides[commentID] = side
		default:
			delivery, err := scanCommentDelivery(rows, afterDelivery...)
			if err != nil {
				return nil, err
			}
			side := sides[delivery.CommentID]
			side.deliveries = append(side.deliveries, delivery)
			sides[delivery.CommentID] = side
		}
	}
	return sides, rows.Err()
}

func addCommentSideRow(row pgx.Row, kindColumn, fields int, sides map[string]commentSideRows) error {
	if kindColumn < 0 {
		return errors.New("read comment side tables: no column is named mention")
	}
	var isMention bool
	kind := make([]any, fields)
	kind[kindColumn] = &isMention
	if err := row.Scan(kind...); err != nil {
		return err
	}
	if isMention {
		var commentID string
		var mention model.Mention
		if err := row.Scan(&commentID, &mention.Target, nil, &mention.Delivery, &mention.SessionID,
			nil, nil, nil, nil, nil, nil, &mention.AddedAt, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return err
		}
		side := sides[commentID]
		side.mentions = append(side.mentions, mention)
		sides[commentID] = side
		return nil
	}
	delivery, err := scanCommentDelivery(row, nil)
	if err != nil {
		return err
	}
	side := sides[delivery.CommentID]
	side.deliveries = append(side.deliveries, delivery)
	sides[delivery.CommentID] = side
	return nil
}
