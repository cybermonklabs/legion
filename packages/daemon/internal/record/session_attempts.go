package record

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	SessionWanted   = "wanted"
	SessionStarting = "starting"
	SessionRunning  = "running"
	SessionWaiting  = "waiting"
	SessionFailed   = "failed"
	SessionEnded    = "ended"
)

type SessionAttempt struct {
	ID, Issue, Role, AgentKey, RequestID, RuntimeHandle, Claim, SessionID, State, Cause string
	Revision, RunEpoch, ModeEpoch                                                       int64
	LaunchGeneration                                                                    uint64
	KeyedLossGeneration                                                                 *uint64
	KeyedLossRecorded                                                                   bool
	IntentAt                                                                            time.Time
	ReceiptAt, EndedAt, CancelDueAt, CompletedAt                                        *time.Time
}

const sessionAttemptColumns = `attempt_id::text, issue_key, revision, run_epoch, mode_epoch,
	role, agent_key, coalesce(request_id::text, ''), runtime_handle, claim_token, launch_generation,
	session_id, state, cause, intent_at, receipt_at, ended_at, cancel_due_at, completed_at,
	keyed_loss_generation, keyed_loss_recorded`

const liveSessionAttempt = `state in ('wanted', 'starting', 'running', 'waiting')`

func readSessionAttempt(row pgx.Row) (SessionAttempt, bool, error) {
	var a SessionAttempt
	err := row.Scan(&a.ID, &a.Issue, &a.Revision, &a.RunEpoch, &a.ModeEpoch, &a.Role, &a.AgentKey,
		&a.RequestID, &a.RuntimeHandle, &a.Claim, &a.LaunchGeneration, &a.SessionID, &a.State,
		&a.Cause, &a.IntentAt, &a.ReceiptAt, &a.EndedAt, &a.CancelDueAt, &a.CompletedAt,
		&a.KeyedLossGeneration, &a.KeyedLossRecorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionAttempt{}, false, nil
	}
	return a, err == nil, err
}

func WantSessionAttempt(ctx context.Context, tx pgx.Tx, a SessionAttempt) (SessionAttempt, bool, error) {
	row, added, err := readSessionAttempt(tx.QueryRow(ctx, `insert into session_attempts
		(attempt_id, issue_key, revision, run_epoch, mode_epoch, role, agent_key, request_id,
		 runtime_handle, claim_token, session_id, state, intent_at)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8::text, '')::uuid, $9, $10, $11, 'wanted', $12)
		on conflict do nothing returning `+sessionAttemptColumns,
		a.ID, a.Issue, a.Revision, a.RunEpoch, a.ModeEpoch, a.Role, a.AgentKey, a.RequestID,
		a.RuntimeHandle, a.Claim, a.SessionID, a.IntentAt))
	if err != nil || added {
		return row, added, err
	}
	row, _, err = readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts
		where attempt_id = $1 or request_id = nullif($2::text, '')::uuid
		   or (claim_token = $3 and `+liveSessionAttempt+`)
		order by (request_id = nullif($2::text, '')::uuid) desc nulls last, intent_at desc limit 1`,
		a.ID, a.RequestID, a.Claim))
	return row, false, err
}

func LiveSessionAttemptForClaim(ctx context.Context, tx pgx.Tx, claim string) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts
		where claim_token = $1 and `+liveSessionAttempt, claim))
}

func ReadSessionAttempt(ctx context.Context, tx pgx.Tx, id string) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts where attempt_id = $1`, id))
}

// StartSessionAttempt may move an unreceipted launch to a newer supervisor generation
// without changing the attempt or its reserved session. Receipt checks still require an exact generation.
func StartSessionAttempt(ctx context.Context, tx pgx.Tx, id string, generation uint64, session string) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `update session_attempts set state = 'starting',
		launch_generation = $2, session_id = $3,
		keyed_loss_generation = case when cause = $4 then coalesce(keyed_loss_generation, $2) else keyed_loss_generation end
		where attempt_id = $1 and cancel_due_at is null
		and (state = 'wanted' or (state = 'starting' and receipt_at is null
		  and launch_generation <= $2 and session_id = $3))
		returning `+sessionAttemptColumns, id, generation, session, SessionKeyLost))
}

func RunSessionAttempt(ctx context.Context, tx pgx.Tx, id string, generation uint64, session string, at time.Time) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `update session_attempts set state = 'running',
		agent_key = coalesce(nullif(agent_key, ''), 'fresh:' || attempt_id::text), receipt_at = $4
		where attempt_id = $1 and launch_generation = $2 and session_id = $3 and state = 'starting'
		returning `+sessionAttemptColumns, id, generation, session, at))
}

func FinishSessionAttempt(ctx context.Context, tx pgx.Tx, id string, generation uint64, state, cause string, at time.Time) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `update session_attempts set state = $3, cause = $4, ended_at = $5
		where attempt_id = $1 and launch_generation = $2 and `+liveSessionAttempt+` returning `+sessionAttemptColumns, id, generation, state, cause, at))
}

func KeepEngineSessionFactRevision(ctx context.Context, tx pgx.Tx, requestID, attemptID string, observedRevision int64) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, `insert into engine_session_fact_revisions (request_id, attempt_id, expected_revision)
		values ($1, $2, $3)
		on conflict (request_id) do update set expected_revision = engine_session_fact_revisions.expected_revision
		returning expected_revision`, requestID, attemptID, observedRevision).Scan(&revision)
	return revision, err
}

type EngineFirstTurn struct {
	AttemptID, SessionID, RequestID string
}

func ReadyEngineFirstTurns(ctx context.Context, tx pgx.Tx, project string) ([]EngineFirstTurn, error) {
	rows, err := tx.Query(ctx, `select a.attempt_id::text, a.session_id, a.request_id::text from session_attempts a
		join engine_issues i on i.issue_key = a.issue_key and i.project = $1 and i.mode = 'a2'
		  and i.run_epoch = a.run_epoch and i.mode_epoch = a.mode_epoch
		where a.state = 'running' and a.request_id is not null and a.first_turn_sent_at is null
		  and a.cancel_due_at is null
		  and a.completed_at is null
		  and a.receipt_at is not null and a.session_id <> ''
		  and i.status in `+engineWorkingStatuses+`
		order by a.receipt_at, a.attempt_id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineFirstTurn])
}

func MarkEngineFirstTurn(ctx context.Context, tx pgx.Tx, turn EngineFirstTurn, at time.Time) error {
	_, err := tx.Exec(ctx, `update session_attempts set first_turn_sent_at = $3
		where attempt_id = $1 and session_id = $2 and first_turn_sent_at is null`, turn.AttemptID, turn.SessionID, at)
	return err
}
