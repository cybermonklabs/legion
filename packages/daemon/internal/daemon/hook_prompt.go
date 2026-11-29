package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// hookPromptMessageWindow is how long the message on an issue that names its undelivered hook
// prompts to one role is held before it posts, counted from the end of the first of them: every
// prompt of that role on that issue that ends undelivered inside it is named in that one message
// (tellHookPromptUndelivered), and one that ends after it opens a message of its own.
const hookPromptMessageWindow = time.Hour

// tellHookPromptUndelivered names prompt, which ended undelivered as undelivered says, in the
// message on issue for its role's undelivered prompts, inside tx, and answers when that message
// posts (record.Store.NameUndeliveredHookPrompt, on the daemon's clock, over
// hookPromptMessageWindow). The message row is the window's whole state, so a daemon that restarts
// inside the window adds to the same message. The prompt that opens a message also tells the
// issue's architect, in the same transaction (record.HookPromptUndeliveredNotice,
// hookPromptUndeliveredNotice), so a role that is not coming makes one notice an hour, as it makes
// one message, and the architect can give the words to the role another way.
func (r *outbox) tellHookPromptUndelivered(ctx context.Context, tx pgx.Tx, issue string, prompt record.HookPrompt, undelivered *keptRoleMessageUndelivered) (time.Time, error) {
	now := r.now().UTC()
	posts, opened, err := r.records.NameUndeliveredHookPrompt(ctx, tx, issue, prompt.Role, prompt.Undelivered(undelivered.why), now, hookPromptMessageWindow)
	if err != nil || !opened {
		return posts, err
	}
	notice, err := record.NoticeOf(hookPromptUndeliveredNotice(issue, prompt, undelivered, posts))
	if err != nil {
		return time.Time{}, err
	}
	row, err := record.NewOutboxRow(issue, notice, now)
	if err != nil {
		return time.Time{}, err
	}
	return posts, r.records.Enqueue(ctx, tx, row)
}

// hookPromptUndeliveredNotice is the architect's notice of prompt, a hook's prompt to a role of
// issue that ended undelivered as undelivered says and opened the message on issue that posts at
// posts: which hook and role, why, with the claim's state or the moment the hour was counted from,
// and when the message that carries its words posts.
func hookPromptUndeliveredNotice(issue string, prompt record.HookPrompt, undelivered *keptRoleMessageUndelivered, posts time.Time) texts.HookPromptUndeliveredRecord {
	return texts.HookPromptUndeliveredRecord{NoticeHead: texts.NoticeHead{Kind: texts.HookPromptUndelivered, Issue: issue},
		Hook: prompt.Hook, Role: prompt.Role, Why: undelivered.end, ClaimState: undelivered.claimState, Since: undelivered.since.UTC(),
		MessagePosts: posts.UTC()}
}
