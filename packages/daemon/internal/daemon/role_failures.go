package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var errRoleFailureTaskKeysUnsupported = errors.New("Dispatch still takes only short task ids for failure records")

// roleFailed queues the Dispatch record of a failed start or a lost process of one of the issue's agents.
// The row rides the record lane: a Dispatch that is slow to take it, or that does not serve the route yet,
// holds no relaunch, no notice and no other row of the issue.
func (w *workflowRuntime) roleFailed(f supervise.RoleFailure) {
	c := f.Claim
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	failure := record.RoleFailure{Kind: string(f.Kind), Role: c.Role, Task: f.Task, TaskBinding: f.TaskBinding,
		Session: c.Session, Cause: string(f.Cause), Detail: f.Detail, Launch: f.Launch, At: f.At.UTC()}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if failure.Task == "" && w.bootStore != nil {
			launches, err := w.bootStore.TaskProcessLaunches(ctx, c.Token, f.Launch)
			if err != nil {
				w.log.Warn("read the selected task of the failed process", "claim", c.Token, "launch", f.Launch, "error", err)
				return
			}
			for _, launch := range launches {
				if len(launches) > 1 && launch.EndedAt != nil && !launch.EndedAt.After(f.At) {
					continue
				}
				if failure.TaskBinding != "" {
					w.log.Error("the failed process has more than one task binding", "claim", c.Token, "launch", f.Launch)
					return
				}
				failure.Task, failure.TaskBinding = launch.Task, launch.BindingID
			}
		}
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
		TaskBinding: f.TaskBinding, Session: f.Session, Cause: f.Cause, Detail: f.Detail, Launch: f.Launch, At: f.At}); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == "INVALID_BODY" &&
			strings.HasPrefix(refusal.Message, fmt.Sprintf("task %q is no task: a task is ", f.Task)) {
			err = errors.Join(errRoleFailureTaskKeysUnsupported, err)
		}
		return fmt.Errorf("write the role failure %s of %s: %w", roleFailureKey(f), row.Issue, err)
	}
	return nil
}

func roleFailureKey(f record.RoleFailure) string {
	return fmt.Sprintf("%s/%s/%d/%s", f.Role, f.Task, f.Launch, f.Kind)
}

// roleFailureRefused reports a refusal that will not change on retry. An older receiver's task
// grammar is a deployment mismatch, not a defect in the stored record.
func roleFailureRefused(err error) bool {
	if errors.Is(err, errRoleFailureTaskKeysUnsupported) {
		return false
	}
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
