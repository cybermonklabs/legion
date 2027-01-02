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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var errRoleFailureBindingUnsupported = errors.New("this Dispatch receiver cannot record workflow task failures yet")

func (w *workflowRuntime) roleFailuresWith(ctx context.Context, failures []supervise.RoleFailure, write func(context.Context) error) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := write(ctx); err != nil {
			return err
		}
		for _, failure := range failures {
			if err := w.queueRoleFailure(ctx, tx, failure); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *workflowRuntime) queueRoleFailure(ctx context.Context, tx pgx.Tx, f supervise.RoleFailure) error {
	c := f.Claim
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	failure := record.RoleFailure{Kind: string(f.Kind), Role: c.Role, Task: f.Task,
		Session: c.Session, Cause: string(f.Cause), Detail: f.Detail, Launch: f.Launch, At: f.At.UTC()}
	ref := record.RoleFailureTask{Binding: f.TaskBinding}
	if ref.Binding == "" && c.Locator != nil {
		ended := c.ProcessEndedAt()
		switch {
		case ended.IsZero():
			ended = f.At
		case !c.ProcessEnded.ObservedAt.IsZero():
			ended = c.ProcessEnded.ObservedAt
		}
		launch, ambiguous, err := store.FailedTaskLaunchOf(ctx, tx, c.Token, f.Launch, c.Locator.Incarnation, executionSession(failure), ended)
		if err != nil {
			return fmt.Errorf("read the failed process's task: %w", err)
		}
		switch {
		case ambiguous || (launch.Binding == "" && c.Pending != nil && c.Pending.TaskLaunch != nil):
			ref.Claim, ref.Incarnation, ref.EndedAt = c.Token, c.Locator.Incarnation, ended
			ref.Detail = failure.Detail
			failure.Task, failure.Detail = "", ""
		case launch.Binding != "":
			failure.Task, ref.Binding = launch.Task, launch.Binding
		}
	}
	row, err := record.NewRoleFailureOutboxRow(c.Issue, failure, ref, w.clockNow())
	if err != nil {
		return err
	}
	id, err := w.records.EnqueueID(ctx, tx, row)
	if err != nil {
		return err
	}
	return record.SaveRoleFailureTask(ctx, tx, id, ref)
}

func executionSession(f record.RoleFailure) string {
	if f.Kind == record.RoleFailureStartFailed {
		return ""
	}
	return f.Session
}

func (r *outbox) publishRoleFailure(ctx context.Context, row record.OutboxRow, f record.RoleFailure) error {
	client, ok := r.dispatch.(dispatch.RoleFailureClient)
	if !ok {
		return errors.New("Dispatch client cannot write an issue's role failures")
	}
	binding, err := r.resolveRoleFailureTask(ctx, row, &f)
	if err != nil {
		return err
	}
	if err := client.PostRoleFailure(ctx, row.Issue, dispatch.RoleFailure{Kind: f.Kind, Role: string(f.Role), Task: f.Task,
		TaskBinding: binding, Session: f.Session, Cause: f.Cause, Detail: f.Detail, Launch: f.Launch, At: f.At}); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == "INVALID_BODY" {
			if strings.HasPrefix(refusal.Message, fmt.Sprintf("task %q is no task: a task is ", f.Task)) ||
				(binding != "" && refusal.Message == "this Dispatch receiver does not accept task_binding. Nothing was recorded.") {
				err = errors.Join(errRoleFailureBindingUnsupported, err)
			}
		}
		return fmt.Errorf("write the role failure %s of %s: %w", roleFailureKey(f), row.Issue, err)
	}
	return nil
}

func (r *outbox) resolveRoleFailureTask(ctx context.Context, row record.OutboxRow, f *record.RoleFailure) (string, error) {
	var binding string
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `select id from outbox
			where id = $1 and lease_token = $2 and lease_until > $3 for no key update`,
			row.ID, row.LeaseToken, r.nowFor(row.Kind)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return record.ErrOutboxLeaseLost
		}
		if err != nil || row.Kind != record.OutboxKindRoleFailureWithTask {
			return err
		}
		ref, err := record.ReadRoleFailureTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if ref.Binding != "" {
			binding = ref.Binding
			return nil
		}
		if ref.Claim == "" {
			return errors.New("the queued task failure has no private launch observation")
		}
		launch, ambiguous, err := store.FailedTaskLaunchOf(ctx, tx, ref.Claim, f.Launch, ref.Incarnation, executionSession(*f), ref.EndedAt)
		if err != nil {
			return err
		}
		if ambiguous || launch.Binding == "" {
			return errors.New("the failed task process has no uniquely proved launch yet")
		}
		detail := storetext.Text(ref.Detail)
		if _, err := tx.Exec(ctx, `update outbox set payload = payload || jsonb_build_object('task', $2::text, 'detail', $3::text)
			where id = $1`, id, launch.Task, detail); err != nil {
			return err
		}
		if err := record.SaveRoleFailureTask(ctx, tx, id, record.RoleFailureTask{Binding: launch.Binding}); err != nil {
			return err
		}
		f.Task, f.Detail, binding = launch.Task, detail, launch.Binding
		return nil
	})
	return binding, err
}

func roleFailureKey(f record.RoleFailure) string {
	return fmt.Sprintf("%s/%s/%d/%s", f.Role, f.Task, f.Launch, f.Kind)
}

// roleFailureRefused reports a refusal that will not change on retry. A receiver that does not
// yet accept workflow failure reports may accept the same record after an upgrade.
func roleFailureRefused(err error) bool {
	if errors.Is(err, errRoleFailureBindingUnsupported) {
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
