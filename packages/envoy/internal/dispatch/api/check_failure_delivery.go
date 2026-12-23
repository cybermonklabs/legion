package api

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareCIFailureDelivery) }

type committedCIMessage struct {
	message model.Message
	written storedMessageWrite
}

func prepareCIFailureDelivery(_ context.Context, c *checkStatesSettler, _ string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	var failures []struct{ repo, head, check, run, link string }
	for _, head := range computed.heads {
		for _, check := range head.states {
			link, err := url.Parse(check.ciLink)
			if check.ciRun != "" && err == nil && link.Scheme == "https" && link.Host != "" {
				failures = append(failures, struct{ repo, head, check, run, link string }{head.repo, head.head, check.check, check.ciRun, check.ciLink})
			}
		}
	}
	if len(failures) == 0 || c.standing == nil {
		return nil, nil
	}
	var messages []committedCIMessage
	computed.afterCommit = append(computed.afterCommit, func(ctx context.Context) {
		for _, message := range messages {
			if err := c.standing.s.finishStoredMessage(ctx, &message.message, message.written); err != nil {
				slog.Warn("dispatch: deliver committed CI failure", "message", message.message.ID, "error", err)
			}
		}
	})
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		var published []model.Event
		for _, failure := range failures {
			rows, err := tx.Query(ctx, `select distinct b.task_id from work_pr_bindings b
				join pull_request_heads h on lower(h.repo)=b.repo and h.number=b.number
				join work_tasks t on t.issue_key=b.issue_key and t.task_id=b.task_id
				join issues i on i.key=b.issue_key
				where b.issue_key=$1 and b.repo=$2 and h.head_sha=$3 and h.state='open' and h.read_via is null
				  and t.state='open' and i.status in ('todo','in_progress','review') order by b.task_id`, issue.Key, failure.repo, failure.head)
			if err != nil {
				return nil, err
			}
			tasks, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return nil, err
			}
			for _, task := range tasks {
				source := failure.repo + ":" + failure.head + ":" + failure.check + ":" + failure.run
				created, err := tx.Exec(ctx, `insert into work_ci_failures
					(issue_key,task_id,source_id,repo,head,check_id,failure_link,run_epoch,mode_epoch)
					values ($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict do nothing`, issue.Key, task, source,
					failure.repo, failure.head, failure.check, failure.link, issue.RunEpoch, issue.ModeEpoch)
				if err != nil {
					return nil, err
				}
				if created.RowsAffected() == 0 {
					continue
				}
				var target sql.NullString
				var open bool
				if err := tx.QueryRow(ctx, `select count(*)<>0,(array_agg(session_id order by (role='tester') desc,request_id)
					filter (where session_id is not null))[1] from work_session_requests
					where issue_key=$1 and task_id=$2 and run_epoch=$3 and mode_epoch=$4 and state='wanted' and role in ('tester','reviewer')`,
					issue.Key, task, issue.RunEpoch, issue.ModeEpoch).Scan(&open, &target); err != nil {
					return nil, err
				}
				if target.Valid {
					in := createMessageInput{Body: fmt.Sprintf("Check %s failed on current work for %s. Job log: %s", failure.check, task, failure.link), Target: new("session:" + target.String)}
					var pending committedCIMessage
					var err error
					pending.message, _, err = c.standing.s.writeStoredMessage(ctx, tx, "", nil, in, "steer", false, model.CheckStatesActor, &pending.written)
					if err != nil {
						return nil, err
					}
					messages = append(messages, pending)
				}
				if issue.Mode == "a1" {
					payload := engineevent.WorkCIFailureEngine{}.Payload
					payload.TaskID, payload.ObligationID = task, uuid.NewString()
					if err := tx.QueryRow(ctx, `select coalesce(max((r.payload->>'work_round')::bigint),1)
						from work_reports r join work_session_requests w on w.request_id=r.session_request_id
						where r.issue_key=$1 and r.task_id=$2 and r.state='credited' and w.run_epoch=$3 and w.mode_epoch=$4`,
						issue.Key, task, issue.RunEpoch, issue.ModeEpoch).Scan(&payload.WorkRound); err != nil {
						return nil, err
					}
					row, err := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventWorkCIFailure, model.CheckStatesActor, payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
					if err != nil {
						return nil, err
					}
					fact, err := c.events.Append(ctx, tx, row)
					if err != nil {
						return nil, err
					}
					published = append(published, fact)
				} else if issue.Mode == "a2" && !open {
					var now time.Time
					if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
						return nil, err
					}
					_, event, err := c.events.OpenWorkObligation(ctx, tx, model.CheckStatesActor, engineevent.EngineWorkObligation{
						AddressedIssue: issue.Key, Kind: "check_state", SourceKind: "check_state", SourceID: task + ":" + source, OwedSince: workTime(now),
					})
					if err != nil {
						return nil, err
					}
					if event.ID != 0 {
						published = append(published, event)
					}
				}
			}
		}
		return published, nil
	}, nil
}
