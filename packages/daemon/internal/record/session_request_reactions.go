package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const SessionKeyLost = "keyed_session_lost"

const (
	engineInProgress      = "in_progress"
	engineTesting         = "testing"
	engineNeedsReview     = "needs_review"
	engineRetro           = "retro"
	engineWorkingStatuses = `('` + engineInProgress + `', '` + engineTesting + `', '` + engineNeedsReview + `', '` + engineRetro + `')`
)

func EngineIssueIsWorking(status string) bool {
	switch status {
	case engineInProgress, engineTesting, engineNeedsReview, engineRetro:
		return true
	default:
		return false
	}
}

const currentA2Request = `a.request_id is not null and exists (
	select 1 from engine_issues i where i.issue_key = a.issue_key and i.project = $1
	and i.mode = 'a2' and i.status in ` + engineWorkingStatuses + ` and i.run_epoch = a.run_epoch and i.mode_epoch = a.mode_epoch)`

func ReadyEngineStarts(ctx context.Context, tx pgx.Tx, project string) ([]SessionAttempt, error) {
	rows, err := tx.Query(ctx, `select `+sessionAttemptColumns+` from session_attempts a
		where `+currentA2Request+` and a.state = 'wanted' and a.receipt_at is null
		and a.completed_at is null
		and (a.agent_key = '' or not exists (
			select 1 from session_attempts earlier where earlier.issue_key = a.issue_key
			and earlier.agent_key = a.agent_key and earlier.request_id is not null
			and earlier.run_epoch = a.run_epoch and earlier.mode_epoch = a.mode_epoch
			and earlier.state in ('wanted', 'starting', 'running', 'waiting')
			and (earlier.state <> 'wanted' or earlier.receipt_at is not null
				or (earlier.intent_at, earlier.attempt_id) < (a.intent_at, a.attempt_id))))
		order by a.intent_at, a.attempt_id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectSessionAttempt)
}

func collectSessionAttempt(row pgx.CollectableRow) (SessionAttempt, error) {
	a, _, err := readSessionAttempt(row)
	return a, err
}

func PriorKeyedSession(ctx context.Context, tx pgx.Tx, a SessionAttempt) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts
		where issue_key = $1 and agent_key = $2 and attempt_id <> $3 and request_id is not null
		and run_epoch = $4 and mode_epoch = $5
		and receipt_at is not null and state in ('ended', 'failed', 'exhausted')
		order by receipt_at desc, attempt_id desc limit 1`, a.Issue, a.AgentKey, a.ID, a.RunEpoch, a.ModeEpoch))
}

func RouteEngineStart(ctx context.Context, tx pgx.Tx, id, claim, cause string) (bool, error) {
	tag, err := tx.Exec(ctx, `update session_attempts set claim_token = $2, cause = $3
		where attempt_id = $1 and state = 'wanted' and receipt_at is null`, id, claim, cause)
	return tag.RowsAffected() == 1, err
}

func ReplaceLostEngineSession(ctx context.Context, tx pgx.Tx, id string, generation uint64, session string) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `update session_attempts set session_id = $3, cause = $4, keyed_loss_generation = $2
		where attempt_id = $1 and state = 'starting' and receipt_at is null and launch_generation = $2
		and cause <> $4 returning `+sessionAttemptColumns,
		id, generation, session, SessionKeyLost))
}

func MarkEngineKeyedLossRecorded(ctx context.Context, tx pgx.Tx, attemptID string, generation uint64) error {
	_, err := tx.Exec(ctx, `update session_attempts set keyed_loss_recorded = true
		where attempt_id = $1 and keyed_loss_generation = $2 and not keyed_loss_recorded`, attemptID, generation)
	return err
}

func MarkEngineReportCompleted(ctx context.Context, tx pgx.Tx, issue, requestID, attemptID string, runEpoch, modeEpoch int64, at time.Time) error {
	_, err := tx.Exec(ctx, `update session_attempts set completed_at = $6
		where issue_key = $1 and request_id = $2 and attempt_id = $3 and run_epoch = $4 and mode_epoch = $5
		and completed_at is null and `+liveSessionAttempt, issue, requestID, attemptID, runEpoch, modeEpoch, at)
	return err
}

func PendingEngineCompletions(ctx context.Context, tx pgx.Tx, project string) ([]SessionAttempt, error) {
	rows, err := tx.Query(ctx, `select `+sessionAttemptColumns+` from session_attempts a
		where `+currentA2Request+` and `+liveSessionAttempt+`
		and a.completed_at is not null
		and (a.receipt_at is not null or (a.state = 'wanted' and a.replaces_attempt_id is not null))
		order by a.completed_at, a.attempt_id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectSessionAttempt)
}

func LiveEngineRequestAttempts(ctx context.Context, tx pgx.Tx, project, issue, requestID string, runEpoch, modeEpoch int64) ([]SessionAttempt, error) {
	rows, err := tx.Query(ctx, `select `+sessionAttemptColumns+` from session_attempts a
		where `+currentA2Request+` and `+liveSessionAttempt+`
		and a.issue_key = $2 and a.request_id = $3 and a.run_epoch = $4 and a.mode_epoch = $5
		order by a.intent_at, a.attempt_id`, project, issue, requestID, runEpoch, modeEpoch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectSessionAttempt)
}
