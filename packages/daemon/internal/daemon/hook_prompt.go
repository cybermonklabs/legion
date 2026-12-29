package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const hookPromptMessageWindow = time.Hour

func (r *outbox) tellHookPromptUndelivered(ctx context.Context, tx pgx.Tx, issue string, prompt record.HookPrompt, why string) (time.Time, error) {
	now := r.now().UTC()
	posts, opened, err := r.records.NameUndeliveredHookPrompt(ctx, tx, issue, prompt.Role, prompt.Undelivered(why), now, hookPromptMessageWindow)
	if err != nil || !opened {
		return posts, err
	}
	notice, err := record.NewOutboxRow(issue, hookPromptUndeliveredNotice(issue, prompt, why, posts), now)
	if err != nil {
		return time.Time{}, err
	}
	return posts, r.records.Enqueue(ctx, tx, notice)
}

func hookPromptUndeliveredNotice(issue string, prompt record.HookPrompt, why string, posts time.Time) record.Notice {
	return record.Notice{Kind: record.HookPromptUndeliveredNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Legion hook %s's prompt to the %s of %s was not delivered, because %s. "+
			"A comment on %s names it with its words, with every other prompt to the %s that ends undelivered before that comment posts at %s. "+
			"Give the words to the %s another way if its round still needs them.",
			prompt.Hook, prompt.Role, issue, why, issue, prompt.Role, posts.UTC().Format(time.RFC3339), prompt.Role)}
}
