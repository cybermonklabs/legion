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
	rows, err := readWorkAcceptanceRows(ctx, c.pool, issue, "", 0, workAcceptanceRows)
	if err != nil {
		return nil, err
	}
	for rest := rows; len(rest) > 0; {
		first := rest[0]
		end := 1
		for end < len(rest) && rest[end].Repo == first.Repo && rest[end].Number == first.Number {
			end++
		}
		c.standing.classifyWorkAcceptances(ctx, issue, first.Repo, first.Head, first.BaseRef, rest[:end])
		rest = rest[end:]
	}
	changed := rows[:0]
	for _, row := range rows {
		if row.Standing.EvidenceID == nil {
			continue
		}
		state := row.Standing.Standing
		if state == "unread" && row.Head != nil && c.standing.worker != nil {
			computed.retry = true
		}
		targetChanged := state != "unread" && row.Head != nil && (row.SettledHead == nil || *row.SettledHead != *row.Head)
		if state != row.Stored || targetChanged {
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
			write, err := tx.Exec(ctx, `update work_acceptance_receipts a
				set standing=$2,standing_head=case when $2<>'unread' then $6::text end
				where a.evidence_id=$1 and a.standing=$3 and a.run_epoch=$4 and a.mode_epoch=$5
				and a.standing_head is not distinct from $8::text and exists (
					select 1 from work_pr_bindings b
					left join lateral (`+workAcceptanceHead+`) h on true
					where b.issue_key=a.issue_key and b.task_id=a.task_id and b.repo=a.repo and b.number=a.number
					and h.head_sha is not distinct from $6::text and h.base_ref is not distinct from $7::text)`,
				*item.EvidenceID, item.Standing, r.Stored, issue.RunEpoch, issue.ModeEpoch, r.Head, r.BaseRef, r.SettledHead)
			if err != nil {
				return nil, err
			}
			if write.RowsAffected() == 0 || item.Standing == r.Stored {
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
