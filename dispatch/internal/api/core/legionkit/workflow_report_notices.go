package legionkit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type reportNoticeKey struct {
	Owner, Key, Issue, RecipientIssue, Attempt string
	Launch                                     int64
}

// SettleReportNotices writes deliveries for final worker refusals whose executing team has an architect.
func (s *Server) SettleReportNotices(ctx context.Context) error {
	if s.Deps.Store == nil {
		return nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	now := s.Clock().Now().UTC()
	rows, err := pool.Query(ctx, `select n.key_owner, n.request_key, n.issue_key, n.recipient_issue_key, n.run_id::text, n.launch
		from workflow_run_report_notices n
		join lateral (
			select daemon_proven from issue_role_session_holders
			where issue_key = n.recipient_issue_key and role = 'architect'
			order by works_step desc, recorded_at desc, session collate "C" desc limit 1
		) architect on architect.daemon_proven
		where not n.pending and n.settled_at is null and n.due_at <= $1
		order by n.due_at, n.key_owner, n.request_key limit $2`, now, conversationkit.Of(s.Server).SweepBatchSize())
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reportNoticeKey])
	if err != nil {
		return err
	}
	var failures error
	for _, key := range keys {
		if core.SweepStopped(ctx) {
			return errors.Join(failures, core.ErrSweepCutoff)
		}
		if err := s.settleReportNotice(ctx, key, now); err != nil {
			failures = errors.Join(failures, fmt.Errorf("settle worker report notice for %s: %w", key.Issue, err))
		}
	}
	return failures
}

func (s *Server) settleReportNotice(ctx context.Context, key reportNoticeKey, now time.Time) error {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(key.RecipientIssue))
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var code, reason string
	err = tx.QueryRow(ctx, `select code, reason from workflow_run_report_notices
		where key_owner = $1 and request_key = $2 and not pending and settled_at is null and due_at <= $3
		for update`, key.Owner, key.Key, now).Scan(&code, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, key.RecipientIssue)
	if err != nil || architect == "" {
		return err
	}
	body := fmt.Sprintf("Dispatch refused the saved report for %s, attempt %s, launch %d (%s). %s", key.Issue, key.Attempt, key.Launch, code, reason)
	events, err := AppendTaskNotices(ctx, tx, s.Deps.Events, key.RecipientIssue, TaskWorkflowActor, []TaskNoticeMessage{{Session: architect, Body: body}})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update workflow_run_report_notices set settled_at = $3
		where key_owner = $1 and request_key = $2 and not pending`, key.Owner, key.Key, now); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, events...)
	return nil
}
