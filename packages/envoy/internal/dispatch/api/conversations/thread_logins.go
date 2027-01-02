package conversations

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func commentThreadLogins(ctx context.Context, tx pgx.Tx, comment model.Comment) ([]string, error) {
	if comment.IssueKey != nil || comment.ArtifactID != nil {
		return events.ThreadLogins(ctx, tx, core.CommentThread(comment))
	}
	if comment.ReplyTo == nil {
		return core.DirectThreadLogins(comment.Author), nil
	}
	var root model.Actor
	if err := tx.QueryRow(ctx, `select author from comments where id = $1`, *comment.ReplyTo).Scan(&root); err != nil {
		return nil, fmt.Errorf("read the author of conversation root %s: %w", *comment.ReplyTo, err)
	}
	return core.DirectThreadLogins(root), nil
}
