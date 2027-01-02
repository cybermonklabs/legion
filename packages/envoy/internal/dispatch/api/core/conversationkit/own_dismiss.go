package conversationkit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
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
	return login, core.LockPersonMarks(ctx, tx, login)
}

const ownAgentReplyOpener = `
	select root.author ->> 'id' from comments parent
	join comments root on root.id = case when parent.reply_to is null then parent.id else parent.reply_to end
	where parent.id = $1 and root.author ->> 'kind' = 'user'`

const ownAgentReplyLockRoot = `select 1 from comments where id = $1 for update`

func queueOwnAgentReplyRootLock(b *store.WriteBatch, root string) {
	b.QueueLockWait("lock the Agent thread root", ownAgentReplyLockRoot, root)
}

var ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead = ownAgentReplyMarks(""), ownAgentReplyMarks("$5")

// ownAgentReplyMarks marks the replies under the post $4, a conversation of the person $1 with an agent, as read where the
// request of the person's own reply may read them. $1 and $2 both hold their canonical login, and $3 is null.
func ownAgentReplyMarks(viewer string) string {
	shown := "true"
	if viewer != "" {
		shown = inboxsql.ReplyRead("reply", "root.session_id", viewer)
	}
	return marks.ReadConversationsSQL(inboxsql.ConversationReads(
		`array(select c.id from comments c where c.id = $4 and `+inboxsql.MyAgentRootFilter("c")+`)`, shown, viewer))
}
