package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const hookPromptMessageWindow = time.Hour

func (r *outbox) recordHookPromptUndelivered(ctx context.Context, tx pgx.Tx, row record.OutboxRow, prompt record.HookPrompt, ended *keptRoleMessageUndelivered) error {
	posts, err := r.tellHookPromptUndelivered(ctx, tx, row.Issue, prompt, ended.reason(), ended.doubt)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		line := "outbox hook prompt finished undelivered; the issue's comment names it"
		if ended.doubt != "" {
			line = "outbox hook prompt finished with no word whether it was delivered; the issue's comment names it"
		}
		r.log.Warn(line, "row", row.ID, "issue", row.Issue,
			"hook", prompt.Hook, "role", prompt.Role, "comment_posts_at", posts, "error", storetext.FarSideError(ended.Error()))
	})
	return nil
}

func (r *outbox) tellHookPromptUndelivered(ctx context.Context, tx pgx.Tx, issue string, prompt record.HookPrompt, why, doubt string) (time.Time, error) {
	now := r.now().UTC()
	posts, opened, err := r.records.NameUndeliveredHookPrompt(ctx, tx, issue, prompt.Role, prompt.Undelivered(why, doubt), now, hookPromptMessageWindow)
	if err != nil || !opened {
		return posts, err
	}
	notice, err := record.NewOutboxRow(issue, hookPromptUndeliveredNotice(issue, prompt, why, doubt != "", posts), now)
	if err != nil {
		return time.Time{}, err
	}
	return posts, r.records.Enqueue(ctx, tx, notice)
}

func hookPromptUndeliveredNotice(issue string, prompt record.HookPrompt, why string, unknown bool, posts time.Time) record.Notice {
	outcome := "was not delivered, because " + why + "."
	if unknown {
		outcome = "ended, because " + why + ". The daemon does not know whether its words reached a session."
	}
	return record.Notice{Kind: record.HookPromptUndeliveredNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Legion hook %s's prompt to the %s of %s %s "+
			"A comment on %s names it with its words, with every other prompt to the %s that ends without word of a delivery before that comment posts at %s. "+
			"Give the words to the %s another way if its round still needs them.",
			prompt.Hook, prompt.Role, issue, outcome, issue, prompt.Role, posts.UTC().Format(time.RFC3339), prompt.Role)}
}
