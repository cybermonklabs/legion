package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func cancelledOverdueAnswer() engineevent.EngineHTTPAnswer {
	reason := "premise_stale"
	return engineevent.EngineHTTPAnswer{Answer: "cancelled", Reason: &reason}
}

func overdueChildParent(ctx context.Context, tx pgx.Tx, child, source string) (string, error) {
	var parent string
	err := tx.QueryRow(ctx, `select p.key from issues i
		join issues p on p.key=i.parent_key and p.status in ('in_progress','testing','needs_review','retro')
		join issue_eligibility e on e.issue_key=i.key and e.eligible
		where i.key=$1 and i.status='todo' and $2 = i.key||':'||i.run_epoch||':'||e.eligibility_revision`, child, source).Scan(&parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return parent, err
}

func (s *server) openOverdueChild(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, in engineevent.EngineObligationRequest) (engineevent.EngineHTTPAnswer, error) {
	parent, err := overdueChildParent(ctx, tx, issue.Key, in.SourceID)
	if err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	if parent == "" {
		return cancelledOverdueAnswer(), nil
	}
	id, err := s.openOverdueChildForParent(ctx, tx, actor, parent, issue.Key, in.SourceID, in.OwedSince, in.Deadline)
	if err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	return committedWorkFactAnswer(engineevent.EngineRequestObligationResult{ObligationID: id, AddressedIssue: parent})
}

func (s *server) openOverdueChildForParent(ctx context.Context, tx pgx.Tx, actor model.Actor, parent, child, source, owed, deadline string) (string, error) {
	var revision int64
	if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key=$1),0)`, parent).Scan(&revision); err != nil {
		return "", err
	}
	id, _, err := s.openWorkObligation(ctx, tx, actor, engineevent.EngineWorkObligation{
		AddressedIssue: parent, SubjectIssue: &child, Kind: "overdue_child", SourceKind: "overdue_child",
		SourceID: source, OwedSince: owed, Deadline: deadline, RecordRevision: revision,
	})
	return id, err
}

func decisionObligationKeys(body engineevent.EngineWorkDecisionRequest) []string {
	keys := slices.Clone(body.ObligationIDs)
	for _, deferral := range body.Defer {
		keys = append(keys, deferral.ObligationID)
	}
	return keys
}

func (s *server) recheckOverdueChildDecisions(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, ids []string) (found, stale bool, err error) {
	if len(ids) == 0 {
		return false, false, nil
	}
	type overdue struct {
		ID, Child, Source, State string
		Owed, Deadline           time.Time
	}
	rows, err := tx.Query(ctx, `select obligation_id::text,subject_issue,source_id,state,owed_since,deadline from work_obligations
		where addressed_issue=$1 and kind='overdue_child' and obligation_id::text=any($2) order by obligation_id`, issue.Key, ids)
	if err != nil {
		return false, false, err
	}
	pending, err := pgx.CollectRows(rows, pgx.RowToStructByPos[overdue])
	if err != nil {
		return false, false, err
	}
	for _, item := range pending {
		found = true
		if item.State != "open" {
			stale = true
			continue
		}
		parent, err := overdueChildParent(ctx, tx, item.Child, item.Source)
		if err != nil {
			return false, false, err
		}
		if parent == issue.Key {
			continue
		}
		stale = true
		if _, err := tx.Exec(ctx, `update work_obligations set state='cancelled',cancel_reason='premise_stale'
			where addressed_issue=$1 and obligation_id=$2 and state='open'`, issue.Key, item.ID); err != nil {
			return false, false, err
		}
		architect := engineevent.WorkObligationCancelledArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		architect.Payload.ObligationID, architect.Payload.Reason = item.ID, "premise_stale"
		architect.Payload.Detail = fmt.Sprintf("%s is no longer waiting for admission as this issue's child.", item.Child)
		engine := engineevent.WorkObligationCancelledEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		engine.Payload.ObligationID = item.ID
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkObligationCancelled, architect, engine); err != nil {
			return false, false, err
		}
		if parent != "" {
			if _, err := s.openOverdueChildForParent(ctx, tx, actor, parent, item.Child, item.Source, workTime(item.Owed), workTime(item.Deadline)); err != nil {
				return false, false, err
			}
		}
	}
	return found, stale, nil
}
