package api

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareReviewRounds) }

type reviewRoundRow struct {
	Task       string
	HasRequest bool
	WorkRound  int64
	Standing   engineevent.EngineReviewStanding
}

func readReviewRounds(ctx context.Context, q queryer, issue string) ([]reviewRoundRow, error) {
	rows, err := q.Query(ctx, `select v.task_id,v.request_id is not null,coalesce((r.payload->>'work_round')::bigint,1),
		v.round_id::text,v.report_id::text,case when v.run_epoch=i.run_epoch and v.mode_epoch=i.mode_epoch then v.state else 'superseded' end,
		v.verdict,v.pull_requests,case when v.run_epoch=i.run_epoch and v.mode_epoch=i.mode_epoch then v.standing else 'stale' end,
		v.receipt_revision,v.independent from work_review_rounds v join issues i on i.key=v.issue_key
		left join work_reports r on r.issue_key=v.issue_key and r.report_id=v.report_id
		where v.issue_key=$1 order by v.created_at,v.round_id`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (reviewRoundRow, error) {
		var row reviewRoundRow
		v := &row.Standing
		err := r.Scan(&row.Task, &row.HasRequest, &row.WorkRound, &v.RoundID, &v.EvidenceID, &v.RoundState, &v.Verdict, &v.Reviewed, &v.Standing, &v.ReceiptRevision, &v.Independent)
		return row, err
	})
}

type reviewMove struct {
	row             reviewRoundRow
	heads           []engineevent.EnginePullRequestHead
	state, standing string
}

func prepareReviewRounds(ctx context.Context, c *checkStatesSettler, issue string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	rounds, err := readReviewRounds(ctx, c.pool, issue)
	if err != nil || len(rounds) == 0 {
		return nil, err
	}
	current, err := readWorkAcceptances(ctx, c.pool, issue)
	if err != nil {
		return nil, err
	}
	byTask := make(map[string][]workAcceptance)
	for _, pr := range current {
		if pr.Head != nil && commitid.Valid(*pr.Head) {
			byTask[pr.Standing.TaskID] = append(byTask[pr.Standing.TaskID], pr)
		}
	}
	var changes []reviewMove
	for _, row := range rounds {
		v := row.Standing
		if v.RoundState == "superseded" {
			continue
		}
		if v.RoundState == "pending" && row.HasRequest {
			continue
		}
		state, standing := "ready", "unread"
		if !row.HasRequest {
			state = "pending"
		}
		if v.EvidenceID != nil {
			standing = "holds"
		}
		bound := byTask[row.Task]
		heads := make([]engineevent.EnginePullRequestHead, 0, len(bound))
		for _, pr := range bound {
			head := ""
			if pr.Head != nil {
				head = *pr.Head
			}
			heads = append(heads, engineevent.EnginePullRequestHead{Repo: pr.Repo, Number: pr.Number, Head: head})
		}
		if len(heads) != len(v.Reviewed) {
			state, standing = "superseded", "stale"
		} else {
			for i, pr := range heads {
				old := v.Reviewed[i]
				if pr.Repo != old.Repo || pr.Number != old.Number {
					state, standing = "superseded", "stale"
					break
				}
				switch c.standing.acceptanceStandingOf(ctx, issue, pr.Repo, bound[i].Head, bound[i].BaseRef, &old.Head) {
				case "stale":
					state, standing = "superseded", "stale"
				case "unread":
					if state != "superseded" {
						state, standing = "unread", "unread"
					}
				}
			}
		}
		if state == "unread" && c.standing.worker != nil {
			computed.retry = true
		}
		if state != v.RoundState || standing != v.Standing {
			changes = append(changes, reviewMove{row: row, heads: heads, state: state, standing: standing})
		}
	}
	if len(changes) == 0 {
		return nil, nil
	}
	return func(ctx context.Context, tx pgx.Tx, current engineIssue) ([]model.Event, error) {
		var published []model.Event
		appendEvent := func(kind string, architect, engine any) error {
			row := events.EngineWorkEvent(issueOwner(current.Key).event(kind, model.CheckStatesActor, nil), architect, engine)
			stored, err := c.events.Append(ctx, tx, row)
			if err == nil {
				published = append(published, stored)
			}
			return err
		}
		for _, move := range changes {
			v := move.row.Standing
			got, err := reviewHeads(ctx, tx, current.Key, move.row.Task)
			if err != nil {
				return nil, err
			}
			if !slices.Equal(got, move.heads) {
				continue
			}
			changed, err := tx.Exec(ctx, `update work_review_rounds set state=$2,standing=$3 where round_id=$1
				and state=$4 and standing=$5 and run_epoch=$6 and mode_epoch=$7 and report_id is not distinct from $8::text::uuid`,
				v.RoundID, move.state, move.standing, v.RoundState, v.Standing, current.RunEpoch, current.ModeEpoch, v.EvidenceID)
			if err != nil {
				return nil, err
			}
			if changed.RowsAffected() == 0 {
				continue
			}
			for _, pr := range v.Reviewed {
				if move.state != v.RoundState {
					architect, engine := reviewRoundEnvelopes(current, v.RoundID, move.state, move.row.Task, pr)
					if err := appendEvent(engineevent.EngineEventReviewReadyChanged, architect, engine); err != nil {
						return nil, err
					}
				}
				if v.EvidenceID != nil && v.ReceiptRevision != nil && v.Standing != move.standing {
					architect, engine := evidenceStandingEnvelopes(current, "review_verdict", *v.EvidenceID, move.standing, move.row.Task,
						move.row.WorkRound, pr.Repo, pr.Head, *v.ReceiptRevision, v.Independent)
					if err := appendEvent(engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
						return nil, err
					}
				}
			}
			if move.state != "superseded" || len(got) == 0 || slices.ContainsFunc(got, func(pr engineevent.EnginePullRequestHead) bool { return !commitid.Valid(pr.Head) }) {
				continue
			}
			pending := uuid.NewString()
			ins, err := tx.Exec(ctx, `insert into work_review_rounds(round_id,issue_key,task_id,run_epoch,mode_epoch,pull_requests,state)
				select $1,$2,$3,$4,$5,$6,'pending' where not exists (select 1 from work_review_rounds
				where issue_key=$2 and task_id=$3 and run_epoch=$4 and mode_epoch=$5 and pull_requests=$6 and state in ('pending','ready'))`,
				pending, current.Key, move.row.Task, current.RunEpoch, current.ModeEpoch, got)
			if err != nil {
				return nil, err
			}
			if ins.RowsAffected() != 0 {
				for _, pr := range got {
					architect, engine := reviewRoundEnvelopes(current, pending, "pending", move.row.Task, pr)
					if err := appendEvent(engineevent.EngineEventReviewReadyChanged, architect, engine); err != nil {
						return nil, err
					}
				}
			}
		}
		return published, nil
	}, nil
}
