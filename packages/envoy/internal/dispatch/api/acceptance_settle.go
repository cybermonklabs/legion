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
				and a.evidence_id=(select preferred.evidence_id
					from work_pr_bindings b join issues i on i.key=b.issue_key
					left join lateral (`+workAcceptanceHead+`) h on true
					join lateral (`+preferredWorkAcceptance+`) preferred on true
					where b.issue_key=a.issue_key and b.task_id=a.task_id and b.repo=a.repo and b.number=a.number
					and h.head_sha is not distinct from $6::text and h.base_ref is not distinct from $7::text)`,
				*item.EvidenceID, item.Standing, r.Stored, issue.RunEpoch, issue.ModeEpoch, r.Head, r.BaseRef)
			if err != nil {
				return nil, err
			}
			if write.RowsAffected() == 0 {
				continue
			}
			architect, engine := evidenceStandingEnvelopes(issue, "acceptance", *item.EvidenceID, item.Standing, item.TaskID, item.WorkRound, r.Repo, *item.AcceptedCommit, *item.ReceiptRevision, nil)
			row := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventEvidenceStandingChanged, model.CheckStatesActor, nil), architect, engine)
			written, err := c.events.Append(ctx, tx, row)
			if err != nil {
				return nil, err
			}
			result = append(result, written)
		}
		return result, nil
	}, nil
}
