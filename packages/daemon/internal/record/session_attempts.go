package record

import (
	"context"
	"errors"
	"slices"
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
	IntentAt                                                                            time.Time
	ReceiptAt, EndedAt                                                                  *time.Time
}

const sessionAttemptColumns = `attempt_id::text, issue_key, revision, run_epoch, mode_epoch,
	role, agent_key, coalesce(request_id::text, ''), runtime_handle, claim_token, launch_generation,
	session_id, state, cause, intent_at, receipt_at, ended_at`

const liveSessionAttempt = `state in ('wanted', 'starting', 'running', 'waiting')`

const sameEngineSessionRun = `i.issue_key = a.issue_key and i.project = $1 and i.mode = 'a2'
	and i.run_epoch = a.run_epoch and i.mode_epoch = a.mode_epoch`

var closedEngineSessionStatuses = append([]string{""}, OutOfWorkflowStatuses...)

const currentOpenEngineSessionRun = sameEngineSessionRun + ` and not (i.status = any($2))`

func (i EngineIssue) OpenForEngineSession(project string) bool {
	return i.Project == project && i.Mode == "a2" && !slices.Contains(closedEngineSessionStatuses, i.Status)
}

func (i EngineIssue) CurrentForEngineSession(project string, runEpoch, modeEpoch int64) bool {
	return i.RunEpoch == runEpoch && i.ModeEpoch == modeEpoch && i.OpenForEngineSession(project)
}

func readSessionAttempt(row pgx.Row) (SessionAttempt, bool, error) {
	var a SessionAttempt
	err := row.Scan(&a.ID, &a.Issue, &a.Revision, &a.RunEpoch, &a.ModeEpoch, &a.Role, &a.AgentKey,
		&a.RequestID, &a.RuntimeHandle, &a.Claim, &a.LaunchGeneration, &a.SessionID, &a.State,
		&a.Cause, &a.IntentAt, &a.ReceiptAt, &a.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionAttempt{}, false, nil
	}
	return a, err == nil, err
}

func WantSessionAttempt(ctx context.Context, tx pgx.Tx, a SessionAttempt) (SessionAttempt, bool, error) {
	return insertSessionAttempt(ctx, tx, a, "")
}

// ReplaceSessionAttempt preserves request identity without letting a feed replay create a retry.
func ReplaceSessionAttempt(ctx context.Context, tx pgx.Tx, old SessionAttempt, id string, revision int64, at time.Time) error {
	if _, changed, err := FinishSessionAttempt(ctx, tx, old.ID, old.LaunchGeneration, SessionFailed, "process_lost", at); err != nil || !changed {
		return err
	}
	key := old.AgentKey
	if key == FreshSessionKey(old.ID) {
		key = ""
	}
	_, _, err := insertSessionAttempt(ctx, tx, SessionAttempt{
		ID: id, Issue: old.Issue, Revision: revision, RunEpoch: old.RunEpoch, ModeEpoch: old.ModeEpoch,
		Role: old.Role, RequestID: old.RequestID, RuntimeHandle: old.RuntimeHandle, AgentKey: key,
		Claim: old.Claim, IntentAt: at,
	}, old.ID)
	return err
}

func FreshSessionKey(attemptID string) string { return "fresh:" + attemptID }

func insertSessionAttempt(ctx context.Context, tx pgx.Tx, a SessionAttempt, replaces string) (SessionAttempt, bool, error) {
	row, added, err := readSessionAttempt(tx.QueryRow(ctx, `insert into session_attempts
		(attempt_id, issue_key, revision, run_epoch, mode_epoch, role, agent_key, request_id,
		 runtime_handle, claim_token, session_id, state, intent_at, replaces_attempt_id)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8::text, '')::uuid, $9, $10, $11, 'wanted', $12, nullif($13::text, '')::uuid)
		on conflict do nothing returning `+sessionAttemptColumns,
		a.ID, a.Issue, a.Revision, a.RunEpoch, a.ModeEpoch, a.Role, a.AgentKey, a.RequestID,
		a.RuntimeHandle, a.Claim, a.SessionID, a.IntentAt, replaces))
	if err != nil || added {
		return row, added, err
	}
	row, _, err = readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts
		where attempt_id = $1 or (request_id = nullif($2::text, '')::uuid and replaces_attempt_id is null)
		   or (claim_token = $3 and `+liveSessionAttempt+`)
		order by (attempt_id = $1) desc, (request_id = nullif($2::text, '')::uuid and replaces_attempt_id is null) desc nulls last, intent_at desc limit 1`,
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
		launch_generation = $2, session_id = $3 where attempt_id = $1 and
		(state = 'wanted' or (state = 'starting' and receipt_at is null
		  and launch_generation <= $2 and session_id = $3))
		returning `+sessionAttemptColumns, id, generation, session))
}

func RequeueEngineLaunch(ctx context.Context, tx pgx.Tx, id string, generation uint64) error {
	_, err := tx.Exec(ctx, `update session_attempts set state = 'wanted'
		where attempt_id = $1 and launch_generation = $2 and state = 'starting' and receipt_at is null`, id, generation)
	return err
}

func RunSessionAttempt(ctx context.Context, tx pgx.Tx, id string, generation uint64, session string, at time.Time) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `update session_attempts set state = 'running',
		agent_key = coalesce(nullif(agent_key, ''), $5), receipt_at = $4
		where attempt_id = $1 and launch_generation = $2 and session_id = $3 and state = 'starting'
		returning `+sessionAttemptColumns, id, generation, session, at, FreshSessionKey(id)))
}

func FinishSessionAttempt(ctx context.Context, tx pgx.Tx, id string, generation uint64, state, cause string, at time.Time) (SessionAttempt, bool, error) {
	attempt, changed, err := readSessionAttempt(tx.QueryRow(ctx, `update session_attempts set state = $3, cause = $4, ended_at = $5
		where attempt_id = $1 and launch_generation = $2 and `+liveSessionAttempt+` returning `+sessionAttemptColumns, id, generation, state, cause, at))
	if err != nil || !changed {
		return attempt, changed, err
	}
	if err := SupersedeEngineAttemptWaits(ctx, tx, attempt.ID); err != nil {
		return attempt, true, err
	}
	row, err := NewOutboxRow(attempt.Issue, EngineSessionTerminal{AttemptID: attempt.ID}, at)
	if err != nil {
		return attempt, true, err
	}
	return attempt, true, NewStore().Enqueue(ctx, tx, row)
}

type EngineFirstTurn struct {
	AttemptID, SessionID string
}

type EngineRequestedStart struct {
	ID, Issue, Role, Claim string
	LaunchGeneration       uint64
}

func DoneEngineSessionAttempts(ctx context.Context, tx pgx.Tx, project string) ([]EngineRequestedStart, error) {
	rows, err := tx.Query(ctx, `select a.attempt_id::text, a.issue_key, a.role, a.claim_token, a.launch_generation
		from session_attempts a join engine_issues i on `+sameEngineSessionRun+`
		where i.status = 'done' and `+liveSessionAttempt+`
		order by a.intent_at, a.attempt_id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineRequestedStart])
}

func EngineSessionAttemptDone(ctx context.Context, tx pgx.Tx, project, claim, attempt string, generation uint64) (bool, error) {
	var done bool
	err := tx.QueryRow(ctx, `select exists(select 1 from session_attempts a join engine_issues i on `+sameEngineSessionRun+`
		where i.status = 'done' and a.claim_token = $2 and a.attempt_id = $3
		and a.launch_generation <= $4 and `+liveSessionAttempt+`)`, project, claim, attempt, generation).Scan(&done)
	return done, err
}

func PendingEngineRequestedStarts(ctx context.Context, tx pgx.Tx, project string) ([]EngineRequestedStart, error) {
	rows, err := tx.Query(ctx, `select a.attempt_id::text, a.issue_key, a.role, a.claim_token, a.launch_generation
		from session_attempts a join engine_issues i on `+currentOpenEngineSessionRun+`
		where a.state = 'wanted' and a.receipt_at is null and (a.request_id is not null or a.role = 'architect')
		order by a.intent_at, a.attempt_id`, project, closedEngineSessionStatuses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineRequestedStart])
}

func ReadyEngineFirstTurns(ctx context.Context, tx pgx.Tx, project string) ([]EngineFirstTurn, error) {
	rows, err := tx.Query(ctx, `select a.attempt_id::text, a.session_id from session_attempts a
		join engine_issues i on `+currentOpenEngineSessionRun+`
		where a.state = 'running' and a.request_id is not null and a.first_turn_sent_at is null
		  and a.receipt_at is not null and a.session_id <> ''
		order by a.receipt_at, a.attempt_id`, project, closedEngineSessionStatuses)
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

type EngineAttemptState struct {
	AttemptID, RequestID, Issue, Role, SessionID, State string
}

func ReadEngineAttemptState(ctx context.Context, tx pgx.Tx, project string) ([]EngineAttemptState, error) {
	rows, err := tx.Query(ctx, `select a.attempt_id::text, coalesce(a.request_id::text, ''), a.issue_key,
	  a.role, a.session_id, a.state from session_attempts a
	  join engine_issues i on i.issue_key = a.issue_key and i.project = $1 and i.mode = 'a2'
	    and i.run_epoch = a.run_epoch and i.mode_epoch = a.mode_epoch
	  order by a.issue_key, a.intent_at, a.attempt_id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineAttemptState])
}
