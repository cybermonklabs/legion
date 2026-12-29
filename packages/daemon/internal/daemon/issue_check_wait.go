package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func issueCheckWaits(snapshot dispatch.WorkflowSnapshot) []report.IssueCheckWait {
	if !snapshot.Open || dispatch.Parked(snapshot.Status) {
		return nil
	}
	return snapshot.IssueCheckWaits()
}

func (w *workflowRuntime) scheduleIssueCheckWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	for _, held := range issueCheckWaits(snapshot) {
		if !held.Current || held.Issue != snapshot.Issue {
			continue
		}
		due := record.WaitDue{ID: held.ID, DeclarationEvent: held.DeclarationEvent, IssueCheck: true}
		if held.EndedAt == nil && !issueCheckResultBeforeDeadline(held) {
			if err := w.scheduleIssueCheckWake(ctx, snapshot.Issue, due, held.WakeAt); err != nil {
				return err
			}
		}
		if held.ResultEvent > 0 && held.ResultReceipt == 0 {
			due.ResultEvent = held.ResultEvent
			if err := w.scheduleIssueCheckWake(ctx, snapshot.Issue, due, w.clockNow()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *workflowRuntime) scheduleIssueCheckWake(ctx context.Context, issue string, due record.WaitDue, at time.Time) error {
	row, err := record.NewOutboxRow(issue, due, at)
	if err != nil {
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		id := fmt.Sprintf("%s/%s/%d/%d", issue, due.ID, due.DeclarationEvent, due.ResultEvent)
		fresh, err := w.records.MarkProcessed(ctx, tx, "issue-check-wake", id)
		if err != nil || !fresh {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	})
}

func issueCheckResultBeforeDeadline(held report.IssueCheckWait) bool {
	return held.ResultEvent > 0 && held.ResultAt != nil && !held.ResultAt.After(held.WakeAt)
}

func (r *outbox) issueCheckWaitDue(ctx context.Context, row record.OutboxRow, due record.WaitDue) error {
	client, ok := r.dispatch.(dispatch.IssueCheckWaitClient)
	if !ok {
		return fmt.Errorf("cannot read Dispatch authority for issue wait %s", due.ID)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, row.Issue)
	if dispatch.Missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if snapshot.Issue != row.Issue || snapshot.Project != r.dispatchProject {
		return fmt.Errorf("Dispatch returned workflow %s of %s for issue wait %s of %s", snapshot.Issue, snapshot.Project, due.ID, row.Issue)
	}
	for _, held := range issueCheckWaits(snapshot) {
		if held.Current && held.Issue == row.Issue && held.ID == due.ID && held.DeclarationEvent == due.DeclarationEvent {
			return r.deliverIssueCheckWake(ctx, row, due, held, client)
		}
	}
	return nil
}

func (r *outbox) deliverIssueCheckWake(ctx context.Context, row record.OutboxRow, due record.WaitDue,
	held report.IssueCheckWait, client dispatch.IssueCheckWaitClient,
) error {
	wake := report.IssueCheckWaitWake{DeclarationEvent: held.DeclarationEvent}
	var text string
	if due.ResultEvent > 0 {
		if held.ResultEvent != due.ResultEvent || held.ResultReceipt > 0 {
			return nil
		}
		if held.EndedAt == nil && !issueCheckResultBeforeDeadline(held) {
			return wait.Errorf("the result for issue wait %s waits for its earlier deadline", held.ID)
		}
		wake.ResultEvent = due.ResultEvent
		text = fmt.Sprintf("Dispatch recorded a pass for %s of %s at merge %s. Read the issue and its close basis.", held.Check, held.Issue, held.Merge)
	} else {
		if held.EndedAt != nil || issueCheckResultBeforeDeadline(held) {
			return nil
		}
		if dueAt := held.WakeAt; dueAt.After(r.now()) {
			return wait.Until(dueAt, "the issue wait deadline has not arrived")
		}
		wake.DeadlineEvent = held.DeclarationEvent
		text = fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nRead the issue and its close basis.", held.ID, held.WaitingOn)
	}
	if r.supervisor == nil || r.reportSender == nil {
		return fmt.Errorf("cannot deliver the wake for issue wait %s without the supervisor and session sender", held.ID)
	}
	machine, found := r.supervisor.Machine(claim.Token(held.CurrentClaim))
	if !found || held.CurrentSession == "" {
		return wait.Errorf("issue wait %s waits for the current architect of %s", held.ID, held.Issue)
	}
	c := machine.Published()
	if c.Role != claim.RoleArchitect || c.Token != claim.Token(held.CurrentClaim) || c.Session != held.CurrentSession || c.Issue != row.Issue {
		return wait.Errorf("issue wait %s waits for the proved architect of %s", held.ID, held.Issue)
	}
	wake.Session, wake.Claim, wake.Generation = c.Session, string(c.Token), c.Generation
	var ran, sent bool
	err := machine.SendToHeldSession(ctx, row.Issue, c.Generation, c.Session, func() error {
		ran = true
		active, err := r.issueCheckWakeActive(ctx, row.Issue)
		if err != nil || !active {
			return err
		}
		current, err := client.WorkflowSnapshot(ctx, row.Issue)
		if dispatch.Missing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.Issue != row.Issue || current.Project != r.dispatchProject {
			return fmt.Errorf("Dispatch returned another workflow before sending the wake for issue wait %s", held.ID)
		}
		if !issueCheckWakeStillOwed(current, due, wake) {
			return wait.Errorf("the authority for issue wait %s changed before delivery", held.ID)
		}
		if err := r.reportSender(ctx, notify.Message{
			Target: c.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject), Text: text,
			IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true, ConnectedOnly: true,
		}); err != nil {
			return err
		}
		sent = true
		return nil
	})
	if errors.Is(err, supervise.ErrMachineBusy) {
		return wait.Errorf("issue wait %s waits for the architect's session to settle: %w", held.ID, err)
	}
	if err != nil {
		return err
	}
	if !ran {
		return wait.Errorf("issue wait %s waits for the current architect's live session", held.ID)
	}
	if !sent {
		return nil
	}
	answer, err := client.AcknowledgeIssueCheckWait(ctx, row.Issue, held.ID, wake)
	if err != nil {
		return err
	}
	if answer.ID != held.ID || answer.DeclarationEvent != held.DeclarationEvent ||
		wake.DeadlineEvent > 0 && answer.DeadlineReceipt <= 0 || wake.ResultEvent > 0 && answer.ResultReceipt <= 0 {
		return fmt.Errorf("Dispatch did not acknowledge the wake for issue wait %s", held.ID)
	}
	if r.readAffectedIssue == nil {
		return nil
	}
	return r.readAffectedIssue(ctx, row.Issue)
}

func issueCheckWakeStillOwed(snapshot dispatch.WorkflowSnapshot, due record.WaitDue, wake report.IssueCheckWaitWake) bool {
	for _, held := range issueCheckWaits(snapshot) {
		if !held.Current || held.Issue != snapshot.Issue || held.ID != due.ID || held.DeclarationEvent != due.DeclarationEvent ||
			held.CurrentClaim != wake.Claim || held.CurrentSession != wake.Session {
			continue
		}
		if wake.DeadlineEvent > 0 {
			return held.EndedAt == nil && !issueCheckResultBeforeDeadline(held)
		}
		return held.ResultEvent == wake.ResultEvent && held.ResultReceipt == 0
	}
	return false
}

func (r *outbox) issueCheckWakeActive(ctx context.Context, key string) (bool, error) {
	return store.ReadOnly(ctx, r.pool, "read whether an issue-check wake is still active", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return false, err
		}
		if issue == nil {
			return false, wait.Errorf("the issue record for %s has yet to arrive", key)
		}
		if issue.StoppedBy != "" || !record.InWorkflow(*issue) {
			return false, nil
		}
		var paused bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from project_pauses where project = $1 and ended_at is null)`, r.dispatchProject).Scan(&paused); err != nil {
			return false, err
		}
		if paused {
			return false, wait.Errorf("issue wait of %s waits for project %s to resume", key, r.dispatchProject)
		}
		return true, nil
	})
}
