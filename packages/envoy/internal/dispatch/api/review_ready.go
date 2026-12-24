package api

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func reviewHeads(ctx context.Context, q queryer, key, task string) ([]engineevent.EnginePullRequestHead, error) {
	rows, err := q.Query(ctx, `select b.repo,b.number,h.head_sha from work_pr_bindings b
		join lateral (select h.head_sha from pull_request_heads h where lower(h.repo)=b.repo and h.number=b.number
			and h.state in ('open','merged') and h.read_via is null order by (h.repo=b.repo) desc,h.repo limit 1) h on true
		where b.issue_key=$1 and b.task_id=$2 and h.head_sha <> '' order by b.repo,b.number`, key, task)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[engineevent.EnginePullRequestHead])
}

func pinReviewHeads(ctx context.Context, tx pgx.Tx, issue, task string, checkout engineevent.EngineCheckout) ([]engineevent.EnginePullRequestHead, bool, error) {
	heads, err := reviewHeads(ctx, tx, issue, task)
	if err != nil || len(heads) == 0 {
		return heads, false, err
	}
	matches, err := matchingWorkPullRequests(ctx, tx, issue, task, *checkout.Commit)
	if err != nil {
		return nil, false, err
	}
	commit := strings.ToLower(*checkout.Commit)
	matched, changed := false, false
	for i := range heads {
		pr := &heads[i]
		if !strings.EqualFold(checkout.Repo, pr.Repo) {
			continue
		}
		for _, match := range matches {
			if match.Repo == pr.Repo && match.Number == pr.Number {
				matched = true
				if !match.Current {
					pr.Head = commit
					changed = true
				}
				break
			}
		}
	}
	if !matched {
		for i := range heads {
			if strings.EqualFold(checkout.Repo, heads[i].Repo) {
				heads[i].Head = commit
				changed = true
			}
		}
	}
	return heads, changed, nil
}

func (s *server) attachReviewRound(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, id, task string, heads []engineevent.EnginePullRequestHead, moved bool) error {
	if len(heads) == 0 {
		return nil
	}
	var round string
	err := tx.QueryRow(ctx, `update work_review_rounds set request_id=$1,state='ready' where round_id=(
		select round_id from work_review_rounds where issue_key=$2 and task_id=$3 and run_epoch=$4 and mode_epoch=$5
		  and request_id is null and state='pending' and pull_requests=$6::jsonb order by created_at desc limit 1
	) returning round_id::text`, id, issue.Key, task, issue.RunEpoch, issue.ModeEpoch, heads).Scan(&round)
	if errors.Is(err, pgx.ErrNoRows) {
		round = uuid.NewString()
		_, err = tx.Exec(ctx, `insert into work_review_rounds (round_id,issue_key,task_id,run_epoch,mode_epoch,request_id,pull_requests,state)
			values ($1,$2,$3,$4,$5,$6,$7,'ready')`, round, issue.Key, task, issue.RunEpoch, issue.ModeEpoch, id, heads)
	}
	if err != nil {
		return err
	}
	for _, pr := range heads {
		architect, engine := reviewRoundEnvelopes(issue, round, "ready", task, pr)
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventReviewReadyChanged, architect, engine); err != nil {
			return err
		}
	}
	if moved {
		_, err := tx.Exec(ctx, `select check_states_owe($1)`, issue.Key)
		return err
	}
	return nil
}

func reviewRoundEnvelopes(issue engineIssue, round, state, task string, pr engineevent.EnginePullRequestHead) (engineevent.ReviewReadyChangedArchitect, engineevent.ReviewReadyChangedEngine) {
	architect := engineevent.ReviewReadyChangedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	payload := &architect.Payload
	payload.RoundID, payload.State, payload.TaskID, payload.CheckedCommit = round, state, task, pr.Head
	payload.PullRequest = engineevent.EngineEventPullRequest{Repo: pr.Repo, Number: pr.Number}
	engine := engineevent.ReviewReadyChangedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	engine.Payload.RoundID, engine.Payload.State = round, state
	return architect, engine
}
