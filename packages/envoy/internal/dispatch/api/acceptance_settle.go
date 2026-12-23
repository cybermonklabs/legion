package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareAcceptanceStanding) }

func prepareAcceptanceStanding(ctx context.Context, c *checkStatesSettler, issue string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	if c.standing == nil {
		return nil, nil
	}
	rows, err := readWorkAcceptances(ctx, c.pool, issue)
	if err != nil {
		return nil, err
	}
	changed := rows[:0]
	for _, row := range rows {
		if row.Standing.EvidenceID == nil {
			continue
		}
		state := c.standing.acceptanceStandingOf(ctx, issue, row.Repo, row.Head, row.BaseRef, row.Standing.AcceptedCommit)
		if state == "unread" && c.standing.worker != nil {
			computed.retry = true
		}
		if state != row.Stored {
			row.Standing.Standing = state
			changed = append(changed, row)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		var result []model.Event
		for _, r := range changed {
			item := r.Standing
			write, err := tx.Exec(ctx, `update work_acceptance_receipts a set standing=$2
				where a.evidence_id=$1 and a.standing=$3 and a.run_epoch=$4 and a.mode_epoch=$5
				and exists (select 1 from work_pr_bindings b where b.issue_key=a.issue_key and b.task_id=a.task_id and b.repo=a.repo and b.number=a.number)
				and not exists (select 1 from work_acceptance_receipts newer where newer.issue_key=a.issue_key and newer.task_id=a.task_id
					and newer.repo=a.repo and newer.number=a.number and newer.run_epoch=a.run_epoch and newer.mode_epoch=a.mode_epoch
					and newer.receipt_revision>a.receipt_revision)
				and $6::text is not distinct from (select head_sha from pull_request_heads h where lower(h.repo)=a.repo and h.number=a.number
					and h.read_via is null and h.state in ('open','merged') order by (h.repo=a.repo) desc,h.repo limit 1)
				and $7::text is not distinct from (select base_ref from pull_request_heads h where lower(h.repo)=a.repo and h.number=a.number
					and h.read_via is null and h.state in ('open','merged') order by (h.repo=a.repo) desc,h.repo limit 1)`,
				*item.EvidenceID, item.Standing, r.Stored, issue.RunEpoch, issue.ModeEpoch, r.Head, r.BaseRef)
			if err != nil {
				return nil, err
			}
			if write.RowsAffected() == 0 {
				continue
			}
			payload := evidenceStandingPayload("acceptance", *item.EvidenceID, item.Standing, item.TaskID, item.WorkRound, r.Repo, *item.AcceptedCommit, *item.ReceiptRevision, nil)
			row, err := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventEvidenceStandingChanged, model.CheckStatesActor, payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
			if err != nil {
				return nil, err
			}
			written, err := c.events.Append(ctx, tx, row)
			if err != nil {
				return nil, err
			}
			result = append(result, written)
		}
		return result, nil
	}, nil
}
