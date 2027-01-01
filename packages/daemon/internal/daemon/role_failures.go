package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// roleFailed queues the Dispatch record of a failed start or a lost process of one of the issue's agents.
// The row rides the record lane: a Dispatch that is slow to take it, or that does not serve the route yet,
// holds no relaunch, no notice and no other row of the issue.
func (w *workflowRuntime) roleFailed(f supervise.RoleFailure) {
	c := f.Claim
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	failure := record.RoleFailure{Kind: string(f.Kind), Role: c.Role, Task: f.Task, Session: c.Session,
		Cause: string(f.Cause), Detail: f.Detail, Launch: f.Launch, At: f.At.UTC()}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			row, err := record.NewOutboxRow(c.Issue, failure, w.clockNow())
			if err != nil {
				return err
			}
			return w.records.Enqueue(ctx, tx, row)
		}); err != nil {
			w.log.Warn("queue the Dispatch record of an agent's failed start or lost process", "claim", c.Token,
				"kind", f.Kind, "launch", f.Launch, "error", err)
			return
		}
		w.wakeOutbox(c.Issue, record.OutboxKindRoleFailure)
	}()
}

func (r *outbox) publishRoleFailure(ctx context.Context, row record.OutboxRow, f record.RoleFailure) error {
	client, ok := r.dispatch.(dispatch.RoleFailureClient)
	if !ok {
		return errors.New("Dispatch client cannot write an issue's role failures")
	}
	if err := client.PostRoleFailure(ctx, row.Issue, dispatch.RoleFailure{Kind: f.Kind, Role: string(f.Role), Task: f.Task,
		Session: f.Session, Cause: f.Cause, Detail: f.Detail, Launch: f.Launch, At: f.At}); err != nil {
		return fmt.Errorf("write the role failure %s of %s: %w", roleFailureKey(f), row.Issue, err)
	}
	return nil
}

func roleFailureKey(f record.RoleFailure) string {
	return fmt.Sprintf("%s/%s/%d/%s", f.Role, f.Task, f.Launch, f.Kind)
}

// roleFailureRefused is a refusal that a later try cannot change: Dispatch refused the record's body or its
// writer, or the issue is gone.
func roleFailureRefused(err error) bool {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound:
		return refusal.Code == dispatch.IssueNotFound
	case http.StatusBadRequest, http.StatusForbidden:
		return true
	}
	return false
}
