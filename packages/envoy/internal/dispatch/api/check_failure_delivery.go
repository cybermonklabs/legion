package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareCIFailureDelivery) }

type committedCIMessage struct {
	message model.Message
	written storedMessageWrite
}

type ciFailure struct {
	repo, head, check, link string
	version                 int
	ci, repeat              bool
}

func prepareCIFailureDelivery(ctx context.Context, c *checkStatesSettler, issue string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	var failures []ciFailure
	for _, head := range computed.heads {
		for _, check := range head.states {
			if !check.isCI && check.state == model.PassStandsNo && check.reason == model.PassSubjectReasonFail {
				failures = append(failures, ciFailure{repo: head.repo, head: head.head, check: check.check, version: check.version})
				continue
			}
			if !check.isCI || check.ciRun == "" || !httpsLink(check.ciLink) {
				continue
			}
			var published, repeat bool
			if err := c.pool.QueryRow(ctx, `select coalesce(bool_or(payload->'results' ? $5), false),
				coalesce(bool_or(payload->>'state' = 'no' and payload->>'reason' = 'fail' and payload->>'ci_case' <> ''), false)
				from events where issue_key = $1 and type = $6
				  and payload->>'repo' = $2 and payload->>'head' = $3 and payload->>'check' = $4`,
				issue, head.repo, head.head, check.check, check.ciRun, model.CheckStateChangedEventType).Scan(&published, &repeat); err != nil {
				return nil, fmt.Errorf("read the published states of %s at %s of %s: %w", check.check, head.head, issue, err)
			}
			if !published {
				failures = append(failures, ciFailure{head.repo, head.head, check.check, check.ciLink, check.version, true, repeat})
			}
		}
	}
	if len(failures) == 0 {
		return nil, nil
	}
	var messages []committedCIMessage
	computed.afterCommit = append(computed.afterCommit, func(ctx context.Context) {
		for _, message := range messages {
			c.messages.finishStoredMessage(ctx, &message.message, message.written)
		}
	})
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		if issue.Mode != "a2" {
			return nil, nil
		}
		var published []model.Event
		openForArchitect := func(failure ciFailure) error {
			event, err := c.openCheckFailure(ctx, tx, issue.Key, failure.repo, failure.head, failure.check, failure.version)
			if err == nil && event.ID != 0 {
				published = append(published, event)
			}
			return err
		}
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
			if len(tasks) == 0 {
				continue
			}
			if !failure.ci || failure.repeat {
				if err := openForArchitect(failure); err != nil {
					return nil, err
				}
				continue
			}
			for _, task := range tasks {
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
					if err := openForArchitect(failure); err != nil {
						return nil, err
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

func httpsLink(raw string) bool {
	link, err := url.Parse(raw)
	return err == nil && link.Scheme == "https" && link.Host != ""
}

type failedCICheck struct {
	artifact, check, repo, rowRepo, head string
	number                               int
}

func readFailedCIChecks(ctx context.Context, tx pgx.Tx, issue, task string) ([]failedCICheck, error) {
	rows, err := tx.Query(ctx, `select s.check_artifact_id::text, s.check_block_id, b.repo, h.repo, h.head_sha, b.number
		from work_pr_bindings b
		join pull_request_heads h on lower(h.repo)=b.repo and h.number=b.number and h.state='open' and h.read_via is null
		join check_states s on s.issue_key=b.issue_key and lower(s.repo)=b.repo and s.head_sha=h.head_sha
		where b.issue_key=$1 and b.task_id=$2 and s.state='no' and s.reason='fail' and s.ci_case<>''
		order by s.check_block_id, b.repo, b.number`, issue, task)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (failedCICheck, error) {
		var f failedCICheck
		err := row.Scan(&f.artifact, &f.check, &f.repo, &f.rowRepo, &f.head, &f.number)
		return f, err
	})
}

func (s *server) ciFailureInputs(ctx context.Context, failed []failedCICheck) ([]engineevent.EngineRuntimeInput, error) {
	var inputs []engineevent.EngineRuntimeInput
	documents := map[string][]displaymodel.CheckBlock{}
	for _, f := range failed {
		checks, read := documents[f.artifact]
		if !read {
			markdown, err := s.deps.Docs.Text(ctx, f.artifact)
			if err != nil {
				return nil, fmt.Errorf("read the Verification document %s: %w", f.artifact, err)
			}
			if checks, err = checkBlocksOfRendering(f.artifact, markdown, nil, nil); err != nil {
				return nil, err
			}
			documents[f.artifact] = checks
		}
		at := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == f.check })
		if at < 0 {
			continue
		}
		answers, _, err := checkStatesCIAt(ctx, s.deps.CIRecords, checkStateHead{repo: f.repo, sha: f.head, checks: checks[at : at+1],
			pullRequests: []checkStatePullRequest{{number: f.number, rowRepo: f.rowRepo}}})
		if err != nil && !ciReadSettles(err) {
			return nil, err
		}
		answer := answers[f.check]
		if answer.ci == nil || answer.ci.State != model.CIStateFail || !httpsLink(answer.url) {
			continue
		}
		input, err := json.Marshal(engineevent.EngineRuntimeCheckInput{CheckID: f.check, FailureLink: answer.url})
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, input)
	}
	return inputs, nil
}
