package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/jackc/pgx/v5"
)

func (w *workflowRuntime) noticeHeldRefresh(ctx context.Context, c supervise.Claim, contract int, since time.Time) error {
	if c.Project != w.projectID || !claim.IsIssueKey(c.Issue) || !claim.KeyOfProject(w.dispatchProject, c.Issue) {
		return nil
	}
	named, err := c.Token.NamedForRole(c.Project, c.Issue, c.Role)
	if err != nil {
		return err
	}
	notice := record.Notice{
		Kind:      record.RefreshHeldNotice,
		Role:      c.Role,
		Claim:     named,
		HeldSince: &since,
		Reason: fmt.Sprintf("The %s on %s runs plugin contract %d. Its refresh to contract %d waits for the current turn to end.",
			c.Role, c.Issue, c.PluginContract, contract),
	}
	if c.Pending != nil {
		notice.Phase = c.Pending.Phase
	}
	row, err := record.NewOutboxRow(c.Issue, notice, since)
	if err != nil {
		return err
	}
	event := fmt.Sprintf("%s:%d:%s", c.Token, c.Generation, c.Locator.Incarnation)
	var queued bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = w.records.MarkProcessed(ctx, tx, "refresh-held", event)
		if err != nil || !queued {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("queue the held refresh of %s on %s: %w", c.Token, c.Issue, err)
	}
	if queued {
		w.wakeOutbox(row.Issue, row.Kind)
	}
	return nil
}
