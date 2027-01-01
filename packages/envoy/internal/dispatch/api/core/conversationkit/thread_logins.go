package conversationkit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func MessageThreadRoot(ctx context.Context, q core.Queryer, messageID string, inReplyTo *string) (string, error) {
	if inReplyTo == nil {
		return messageID, nil
	}
	var root string
	if err := q.QueryRow(ctx, core.MessageThreadCTE+`
		select id::text from thread where in_reply_to is null
	`, *inReplyTo).Scan(&root); err != nil {
		return "", fmt.Errorf("find the thread root of message %s: %w", messageID, err)
	}
	return root, nil
}

func DirectThreadLogins(ctx context.Context, tx pgx.Tx, message model.Message) ([]string, error) {
	kind, id := message.Author.Kind, message.Author.ID
	if message.InReplyTo != nil {
		if err := tx.QueryRow(ctx, core.MessageThreadCTE+`
			select coalesce(m.author ->> 'kind', ''), coalesce(m.author ->> 'id', '')
			from messages m join thread t on t.id = m.id
			where t.in_reply_to is null
		`, *message.InReplyTo).Scan(&kind, &id); err != nil {
			return nil, fmt.Errorf("find the thread root's author of message %s: %w", message.ID, err)
		}
	}
	login := model.CanonicalLogin(id)
	if kind != "user" || login == "" {
		return []string{}, nil
	}
	return []string{login}, nil
}
