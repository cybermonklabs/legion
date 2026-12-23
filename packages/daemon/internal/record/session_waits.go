package record

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const MaxWaitAhead = 24 * time.Hour

func DeclareEngineWait(ctx context.Context, tx pgx.Tx, claim string, w EngineWait) (EngineWait, bool, error) {
	attempt, found, err := LiveSessionAttemptForClaim(ctx, tx, claim)
	if err != nil || !found {
		return EngineWait{}, false, err
	}
	issue, found, err := ReadEngineIssue(ctx, tx, w.Issue)
	if err != nil || !found || issue.Mode != "a2" ||
		issue.RunEpoch != attempt.RunEpoch || issue.ModeEpoch != attempt.ModeEpoch {
		return EngineWait{}, false, err
	}
	w.AttemptID, w.RunEpoch, w.ModeEpoch = attempt.ID, issue.RunEpoch, issue.ModeEpoch
	var appliedOrder int64
	if err := tx.QueryRow(ctx, `select greatest($2, coalesce(max(event_seq), 0)), coalesce(max(applied_order), 0)
		from engine_wait_signals where project = $1`, issue.Project, issue.AppliedEventSeq).
		Scan(&w.DeclaredEventSeq, &appliedOrder); err != nil {
		return EngineWait{}, false, err
	}
	w.DeclaredAppliedOrder = &appliedOrder
	return RegisterEngineWait(ctx, tx, w)
}

type WaitPredicate struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

type EngineWait struct {
	ID, AttemptID, Issue, SessionID, WaitingOn, State string
	RunEpoch, ModeEpoch, DeclaredEventSeq             int64
	DeclaredAppliedOrder                              *int64
	Deadline, DeclaredAt                              time.Time
	EndsOn                                            []WaitPredicate
}

const declaredWaitColumns = `wait_id, attempt_id::text, issue_key, run_epoch, mode_epoch,
	session_id, waiting_on, ends_on, deadline, state, declared_at, declared_event_seq, declared_applied_order`

func readEngineWait(row pgx.Row) (EngineWait, bool, error) {
	var w EngineWait
	var predicates []byte
	if err := row.Scan(&w.ID, &w.AttemptID, &w.Issue, &w.RunEpoch, &w.ModeEpoch, &w.SessionID,
		&w.WaitingOn, &predicates, &w.Deadline, &w.State, &w.DeclaredAt, &w.DeclaredEventSeq, &w.DeclaredAppliedOrder); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return EngineWait{}, false, nil
		}
		return EngineWait{}, false, err
	}
	if err := json.Unmarshal(predicates, &w.EndsOn); err != nil {
		return EngineWait{}, false, err
	}
	return w, true, nil
}

func RegisterEngineWait(ctx context.Context, tx pgx.Tx, w EngineWait) (EngineWait, bool, error) {
	attempt, found, err := readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts
		where attempt_id = $1 for update`, w.AttemptID))
	if err != nil || !found || attempt.SessionID != w.SessionID || attempt.Issue != w.Issue ||
		attempt.RunEpoch != w.RunEpoch || attempt.ModeEpoch != w.ModeEpoch {
		return EngineWait{}, false, err
	}
	stored, found, err := readEngineWait(tx.QueryRow(ctx, `select `+declaredWaitColumns+`
		from declared_waits where attempt_id = $1 and wait_id = $2`, w.AttemptID, w.ID))
	if err != nil || found {
		return stored, found, err
	}
	if attempt.State != SessionRunning && attempt.State != SessionWaiting {
		return EngineWait{}, false, nil
	}
	if w.EndsOn == nil {
		existing, found, err := readEngineWait(tx.QueryRow(ctx, `select `+declaredWaitColumns+`
			from declared_waits where attempt_id = $1 and state = 'open'`, w.AttemptID))
		if err != nil || found {
			return existing, found, err
		}
		w.EndsOn = []WaitPredicate{}
	}
	ends, err := json.Marshal(w.EndsOn)
	if err != nil {
		return EngineWait{}, false, err
	}
	if _, err := tx.Exec(ctx, `update declared_waits set state = 'superseded' where attempt_id = $1 and state = 'open'`, w.AttemptID); err != nil {
		return EngineWait{}, false, err
	}
	stored, found, err = readEngineWait(tx.QueryRow(ctx, `insert into declared_waits
		(attempt_id, wait_id, issue_key, run_epoch, mode_epoch, session_id, waiting_on, ends_on,
		 deadline, state, declared_at, declared_event_seq, declared_applied_order)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'open', $10, $11, $12) returning `+declaredWaitColumns,
		w.AttemptID, w.ID, w.Issue, w.RunEpoch, w.ModeEpoch, w.SessionID, w.WaitingOn, ends,
		w.Deadline, w.DeclaredAt, w.DeclaredEventSeq, w.DeclaredAppliedOrder))
	if err != nil {
		return EngineWait{}, false, err
	}
	_, err = tx.Exec(ctx, `update session_attempts set state = 'waiting' where attempt_id = $1`, w.AttemptID)
	return stored, found && err == nil, err
}

// ResolveEngineWait locks the same attempt first as registration. A queued timer cannot end
// a newer wait, and an event committed while a wait registers is visible to the next read.
func ResolveEngineWait(ctx context.Context, tx pgx.Tx, attemptID, waitID string, at time.Time) (bool, error) {
	var state string
	if err := tx.QueryRow(ctx, `select state from session_attempts where attempt_id = $1
		and cancel_due_at is null and completed_at is null for update`, attemptID).Scan(&state); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if state != SessionWaiting {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update declared_waits as w set state = 'woken'
		where w.attempt_id = $1 and w.wait_id = $2 and w.state = 'open'
		  and w.fact_recorded_at is not null
		  and not exists (select 1 from engine_issues i where i.issue_key = w.issue_key
		      and (i.run_epoch <> w.run_epoch or i.mode_epoch <> w.mode_epoch or i.mode <> 'a2'
		          or i.status not in `+engineWorkingStatuses+`))
		  and (w.deadline <= $3 or `+engineWaitMatches+`)`, attemptID, waitID, at)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `update session_attempts set state = 'wanted' where attempt_id = $1`, attemptID)
	return err == nil, err
}

type EngineWaitKey struct{ AttemptID, WaitID string }

func PendingEngineWaitFact(ctx context.Context, tx pgx.Tx) (EngineWaitKey, bool, error) {
	var key EngineWaitKey
	err := tx.QueryRow(ctx, `select w.attempt_id::text, w.wait_id from declared_waits w
		join session_attempts s on s.attempt_id = w.attempt_id and s.state = 'waiting'
		join engine_issues i on i.issue_key = w.issue_key and i.run_epoch = w.run_epoch
		  and i.mode_epoch = w.mode_epoch and i.mode = 'a2'
		  and i.status in `+engineWorkingStatuses+` and s.cancel_due_at is null
		where w.state = 'open' and w.fact_recorded_at is null and s.completed_at is null
		order by w.declared_at, w.attempt_id limit 1`).Scan(&key.AttemptID, &key.WaitID)
	if errors.Is(err, pgx.ErrNoRows) {
		return EngineWaitKey{}, false, nil
	}
	return key, err == nil, err
}

func MarkEngineWaitFact(ctx context.Context, tx pgx.Tx, key EngineWaitKey, at time.Time) error {
	_, err := tx.Exec(ctx, `update declared_waits set fact_recorded_at = $3
		where attempt_id = $1 and wait_id = $2 and fact_recorded_at is null`, key.AttemptID, key.WaitID, at)
	return err
}

// ReadyEngineWaits lists the waits for which current rows already supply a wake condition.
// The settling transaction checks each id again so an obsolete read cannot wake a replacement.
func ReadyEngineWaits(ctx context.Context, tx pgx.Tx, at time.Time) ([]EngineWaitKey, error) {
	rows, err := tx.Query(ctx, `select w.attempt_id::text, w.wait_id from declared_waits w
		join session_attempts s on s.attempt_id = w.attempt_id and s.state = 'waiting'
		join engine_issues i on i.issue_key = w.issue_key and i.run_epoch = w.run_epoch
		  and i.mode_epoch = w.mode_epoch and i.mode = 'a2' and i.status in `+engineWorkingStatuses+`
		where w.state = 'open' and s.cancel_due_at is null and s.completed_at is null
		and w.fact_recorded_at is not null
		and (w.deadline <= $1 or `+engineWaitMatches+`)
		order by w.deadline, w.attempt_id`, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineWaitKey])
}

func NextEngineWaitDeadline(ctx context.Context, tx pgx.Tx) (*time.Time, error) {
	var deadline *time.Time
	err := tx.QueryRow(ctx, `select min(w.deadline) from declared_waits w
		join session_attempts s on s.attempt_id = w.attempt_id and s.state = 'waiting'
		join engine_issues i on i.issue_key = w.issue_key and i.run_epoch = w.run_epoch
		  and i.mode_epoch = w.mode_epoch and i.mode = 'a2'
		  and i.status in `+engineWorkingStatuses+` and s.cancel_due_at is null
		where w.state = 'open' and w.fact_recorded_at is not null and s.completed_at is null`).Scan(&deadline)
	return deadline, err
}

func PendingEngineWake(ctx context.Context, tx pgx.Tx) (EngineWait, bool, error) {
	return readEngineWait(tx.QueryRow(ctx, `select `+declaredWaitColumns+` from declared_waits w
		where w.state = 'woken' and w.delivered_at is null and exists (
		select 1 from session_attempts s join engine_issues i on i.issue_key = s.issue_key
		where s.attempt_id = w.attempt_id and s.state = 'wanted' and i.run_epoch = w.run_epoch
		  and i.status in `+engineWorkingStatuses+` and s.cancel_due_at is null
		  and s.completed_at is null
		  and i.mode_epoch = w.mode_epoch and i.mode = 'a2' and s.session_id = w.session_id)
		order by w.declared_at, w.attempt_id limit 1`))
}

func DeliverEngineWake(ctx context.Context, tx pgx.Tx, w EngineWait, at time.Time) error {
	var current string
	err := tx.QueryRow(ctx, `select state from session_attempts where attempt_id = $1 and session_id = $2
		and cancel_due_at is null and completed_at is null for update`,
		w.AttemptID, w.SessionID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || current != SessionWanted {
		return err
	}
	tag, err := tx.Exec(ctx, `update declared_waits set delivered_at = $3
		where attempt_id = $1 and wait_id = $2 and state = 'woken' and delivered_at is null`, w.AttemptID, w.ID, at)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `update session_attempts set state = 'running' where attempt_id = $1`, w.AttemptID)
	return err
}
