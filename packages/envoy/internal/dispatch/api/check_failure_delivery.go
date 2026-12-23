package api

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareCIFailureDelivery) }

type committedCIMessage struct {
	message model.Message
	written storedMessageWrite
}

func prepareCIFailureDelivery(_ context.Context, c *checkStatesSettler, _ string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	type ciFailure struct {
		repo, head, check, link string
		version                 int
		ci                      bool
	}
	var failures []ciFailure
	for _, head := range computed.heads {
		for _, check := range head.states {
			if !check.isCI && check.state == model.PassStandsNo && check.reason == model.PassSubjectReasonFail {
				failures = append(failures, ciFailure{head.repo, head.head, check.check, "", check.version, false})
			} else if check.isCI && check.ciRun != "" {
				link, err := url.Parse(check.ciLink)
				if err == nil && link.Scheme == "https" && link.Host != "" {
					failures = append(failures, ciFailure{head.repo, head.head, check.check, check.ciLink, check.version, true})
				}
			}
		}
	}
	if len(failures) == 0 {
		return nil, nil
	}
	var messages []committedCIMessage
	computed.afterCommit = append(computed.afterCommit, func(ctx context.Context) {
		for _, message := range messages {
			if err := c.messages.finishStoredMessage(ctx, &message.message, message.written); err != nil {
				slog.Warn("dispatch: deliver committed CI failure", "message", message.message.ID, "error", err)
			}
		}
	})
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		if issue.Mode != "a2" {
			return nil, nil
		}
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
			if !failure.ci {
				if len(tasks) != 0 {
					event, err := c.openCheckFailure(ctx, tx, issue.Key, failure.repo, failure.head, failure.check, failure.version)
					if err != nil {
						return nil, err
					}
					if event.ID != 0 {
						published = append(published, event)
					}
				}
				continue
			}
			for _, task := range tasks {
				source := failure.repo + ":" + failure.head + ":" + failure.check
				created, err := tx.Exec(ctx, `insert into work_ci_failures
					(issue_key,task_id,source_id,repo,head,check_id,failure_link,run_epoch,mode_epoch)
					values ($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict do nothing`, issue.Key, task, source,
					failure.repo, failure.head, failure.check, failure.link, issue.RunEpoch, issue.ModeEpoch)
				if err != nil {
					return nil, err
				}
				if created.RowsAffected() == 0 {
					if _, err := tx.Exec(ctx, `update work_ci_failures set failure_link=$4 where issue_key=$1 and task_id=$2 and source_id=$3
						and run_epoch=$5 and mode_epoch=$6`, issue.Key, task, source, failure.link, issue.RunEpoch, issue.ModeEpoch); err != nil {
						return nil, err
					}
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
					in := createMessageInput{Body: fmt.Sprintf("Check %s failed on current work for %s. Job log: %s", failure.check, task, failure.link), Target: new("session:" + target.String), Delivery: new("steer")}
					var pending committedCIMessage
					delivery, err := validateCreateMessage(&in)
					if err != nil {
						slog.Warn("dispatch: invalid CI failure notice", "issue", issue.Key, "error", err)
						continue
					}
					pending.message, _, err = c.messages.writeStoredMessage(ctx, tx, "", nil, in, delivery, false, model.CheckStatesActor, &pending.written)
					if err != nil {
						return nil, err
					}
					messages = append(messages, pending)
				}
				if !open {
					event, err := c.openCheckFailure(ctx, tx, issue.Key, failure.repo, failure.head, failure.check, failure.version)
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

func (c *checkStatesSettler) openCheckFailure(ctx context.Context, tx pgx.Tx, key, repo, head, check string, version int) (model.Event, error) {
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return model.Event{}, err
	}
	_, event, err := c.events.OpenWorkObligation(ctx, tx, model.CheckStatesActor, engineevent.EngineWorkObligation{
		AddressedIssue: key, Kind: "check_state", SourceKind: "check_state", SourceID: fmt.Sprintf("%s:%s:%s:%d", repo, head, check, version), OwedSince: workTime(now),
	})
	return event, err
}
