package legionkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	body, err := reportNoticeBody(ctx, tx, key, code, reason)
	if err != nil {
		return err
	}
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

func reportNoticeBody(ctx context.Context, tx pgx.Tx, key reportNoticeKey, code, reason string) (string, error) {
	project, _, err := core.IssueProject(ctx, tx, key.RecipientIssue)
	if err != nil {
		return "", err
	}
	reader, misses, err := everyReader(ctx, tx, project)
	if err != nil {
		return "", err
	}
	subject := "for " + key.Issue + ", attempt"
	if misses {
		source, _, err := core.IssueProject(ctx, tx, key.Issue)
		if err != nil {
			return "", err
		}
		if !reader.Reads(source) {
			subject, reason = "of attempt", ""
		} else {
			workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, key.Issue)
			if err != nil {
				return "", err
			}
			named := pullsNamedIn(reason)
			sight, err := noticeSightOf(ctx, tx, reader, workflow, named...)
			if err != nil {
				return "", err
			}
			if sight.cut.FindsHidden() || slices.ContainsFunc(named, func(pull workflowstore.PullReference) bool { return !sight.Names(pull) }) {
				reason = ""
			}
		}
	}
	return strings.TrimSpace(fmt.Sprintf("Dispatch refused the saved report %s %s, launch %d (%s). %s", subject, key.Attempt, key.Launch, code, reason)), nil
}
