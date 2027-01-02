package conversationkit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockOwnAgentReplyMarks(ctx context.Context, tx pgx.Tx, actor model.Actor, replyTo *string) (string, error) {
	login := threads.DirectLogin(actor)
	if login == "" || replyTo == nil || !isRowID(*replyTo) {
		return "", nil
	}
	var opener string
	err := tx.QueryRow(ctx, ownAgentReplyOpener, *replyTo).Scan(&opener)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read who opened the Agent thread of a reply: %w", err)
	}
	if model.CanonicalLogin(opener) != login {
		return "", nil
	}
	return login, core.LockPersonMarks(ctx, tx, login, core.MarksBesideTheInbox)
}

const ownAgentReplyOpener = `
	select root.author ->> 'id' from comments parent
	join comments root on root.id = case when parent.reply_to is null then parent.id else parent.reply_to end
	where parent.id = $1 and root.author ->> 'kind' = 'user'`

const ownAgentReplyLockRoot = `select 1 from comments where id = $1 for update`

func queueOwnAgentReplyRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentReplyLockRoot, root)
}

var ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead = core.OwnAgentReplyMarks(""), core.OwnAgentReplyMarks("$5")
