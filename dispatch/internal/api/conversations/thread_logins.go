package conversations

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func commentThreadLogins(ctx context.Context, tx pgx.Tx, comment model.Comment) ([]string, error) {
	return events.ThreadLogins(ctx, tx, core.CommentThread(comment))
}

func MessageThreadLogins(ctx context.Context, tx pgx.Tx, message model.Message) ([]string, error) {
	if message.IssueKey == nil {
		return conversationkit.DirectThreadLogins(ctx, tx, message)
	}
	root, err := conversationkit.MessageThreadRoot(ctx, tx, message.ID, message.InReplyTo)
	if err != nil {
		return nil, err
	}
	return events.ThreadLogins(ctx, tx, root)
}
