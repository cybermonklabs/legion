package record

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxWaitAhead is inclusive. A deadline already past is due as soon as the wait is recorded.
const MaxWaitAhead = 24 * time.Hour

var ErrEngineWaitAttemptNotRunning = errors.New("the current attempt is not ready to declare a new wait")

func DeclareEngineWait(ctx context.Context, tx pgx.Tx, project, claim string, w EngineWait) (EngineWait, bool, error) {
	return registerEngineWait(ctx, tx, project, `a.claim_token = $5`, claim, w)
}

type WaitPredicate struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

type EngineWait struct {
	ID, AttemptID, Issue, SessionID, WaitingOn, State string
	RunEpoch, ModeEpoch, DeclaredEventSeq             int64
	Deadline, DeclaredAt                              time.Time
	EndsOn                                            []WaitPredicate
}

const declaredWaitColumns = `wait_id, attempt_id::text, issue_key, run_epoch, mode_epoch,
	session_id, waiting_on, ends_on, deadline, state, declared_at, declared_event_seq`

func readEngineWait(row pgx.Row) (EngineWait, bool, error) {
	var w EngineWait
	var predicates []byte
	if err := row.Scan(&w.ID, &w.AttemptID, &w.Issue, &w.RunEpoch, &w.ModeEpoch, &w.SessionID,
		&w.WaitingOn, &predicates, &w.Deadline, &w.State, &w.DeclaredAt, &w.DeclaredEventSeq); err != nil {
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

func RegisterEngineWait(ctx context.Context, tx pgx.Tx, project string, w EngineWait) (EngineWait, bool, error) {
	return registerEngineWait(ctx, tx, project, `a.attempt_id = $5`, w.AttemptID, w)
}

func registerEngineWait(ctx context.Context, tx pgx.Tx, project, selector, identity string, w EngineWait) (EngineWait, bool, error) {
	stamped := w.AttemptID != ""
	var attemptID, state string
	var runEpoch, modeEpoch int64
	err := tx.QueryRow(ctx, `select a.attempt_id::text, a.state, a.run_epoch, a.mode_epoch, i.applied_event_seq
		from session_attempts a join engine_issues i on `+currentOpenEngineSessionRun+`
		where a.issue_key = $3 and a.session_id = $4 and `+selector+` and a.`+liveSessionAttempt+`
		for update of a for share of i`, project, closedEngineSessionStatuses, w.Issue, w.SessionID, identity).
		Scan(&attemptID, &state, &runEpoch, &modeEpoch, &w.DeclaredEventSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return EngineWait{}, false, nil
	}
	if err != nil || (stamped && (w.RunEpoch != runEpoch || w.ModeEpoch != modeEpoch)) {
		return EngineWait{}, false, err
	}
	w.AttemptID, w.RunEpoch, w.ModeEpoch = attemptID, runEpoch, modeEpoch
	stored, found, err := readEngineWait(tx.QueryRow(ctx, `select `+declaredWaitColumns+`
		from declared_waits where attempt_id = $1 and wait_id = $2`, w.AttemptID, w.ID))
	if err != nil {
		return EngineWait{}, false, err
	}
	if found {
		same := stored.WaitingOn == w.WaitingOn && stored.Deadline.Equal(w.Deadline) &&
			slices.EqualFunc(stored.EndsOn, w.EndsOn, func(a, b WaitPredicate) bool {
				return a.Type == b.Type && strings.EqualFold(a.ID, b.ID)
			})
		return stored, same, nil
	}
	if state != SessionRunning && state != SessionWaiting {
		return EngineWait{}, false, ErrEngineWaitAttemptNotRunning
	}
	if w.EndsOn == nil {
		w.EndsOn = []WaitPredicate{}
	}
	ends, err := json.Marshal(w.EndsOn)
	if err != nil {
		return EngineWait{}, false, err
	}
	if err := SupersedeEngineAttemptWaits(ctx, tx, w.AttemptID); err != nil {
		return EngineWait{}, false, err
	}
	stored, found, err = readEngineWait(tx.QueryRow(ctx, `insert into declared_waits
		(attempt_id, wait_id, issue_key, run_epoch, mode_epoch, session_id, waiting_on, ends_on,
		 deadline, state, declared_at, declared_event_seq)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'open', $10,
		 greatest($11, (select max(applied_event_seq) from engine_obligations where issue_key = $3)))
		returning `+declaredWaitColumns,
		w.AttemptID, w.ID, w.Issue, w.RunEpoch, w.ModeEpoch, w.SessionID, w.WaitingOn, ends,
		w.Deadline, w.DeclaredAt, w.DeclaredEventSeq))
	if err != nil {
		return EngineWait{}, false, err
	}
	_, err = tx.Exec(ctx, `update session_attempts set state = 'waiting' where attempt_id = $1`, w.AttemptID)
	return stored, found && err == nil, err
}

func SupersedeEngineAttemptWaits(ctx context.Context, tx pgx.Tx, attemptID string) error {
	_, err := tx.Exec(ctx, `update declared_waits set state = 'superseded' where attempt_id = $1 and state = 'open'`, attemptID)
	return err
}

const engineWaitPredicateMatches = `p->>'type' = 'work.obligation_opened'
	and (p->>'id' is null or lower(p->>'id') = o.obligation_id::text)`

func engineWaitObligationBasis(at string) string {
	return `select min(due.at) as deadline,
		max(o.first_open_event_seq) filter (where due.at <= ` + at + `) as event_seq
		from engine_obligations o
		cross join lateral (select case
			when o.applied_event_seq = o.first_open_event_seq and not exists (
				select 1 from declared_waits prior
				where prior.attempt_id = w.attempt_id
				  and prior.wake_obligation_seq >= o.first_open_event_seq
				  and exists (select 1 from jsonb_array_elements(prior.ends_on) p where ` + engineWaitPredicateMatches + `)
			) then least(` + at + `::timestamptz, o.deadline) else o.deadline end as at) due
		where o.issue_key = w.issue_key and o.state = 'open'
		  and exists (select 1 from jsonb_array_elements(w.ends_on) p where ` + engineWaitPredicateMatches + `)`
}

const engineWaitDeadline = `least(w.deadline, basis.deadline)`

const engineWaitAttemptMatches = `a.attempt_id = w.attempt_id and a.issue_key = w.issue_key
	and a.run_epoch = w.run_epoch and a.mode_epoch = w.mode_epoch and a.session_id = w.session_id`

const currentEngineWaitRows = `from declared_waits w
	join session_attempts a on ` + engineWaitAttemptMatches + `
	join engine_issues i on ` + currentOpenEngineSessionRun

const engineWaitKeyMatches = `w.attempt_id = $3 and w.wait_id = $4`
const engineWaitKeyColumns = `w.attempt_id::text, w.wait_id`
const acknowledgedEngineWait = `a.state = 'waiting' and w.state = 'open' and w.fact_recorded_at is not null`

// ResolveEngineWait locks the same attempt first as registration. A queued timer cannot end
// a newer wait, and an event committed while a wait registers is visible to the next read.
func ResolveEngineWait(ctx context.Context, tx pgx.Tx, project, attemptID, waitID string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `with due_wait as (
		select w.attempt_id, w.wait_id, basis.event_seq `+currentEngineWaitRows+`
		cross join lateral (`+engineWaitObligationBasis("$5")+`) basis
		where `+engineWaitKeyMatches+` and `+acknowledgedEngineWait+`
		  and `+engineWaitDeadline+` <= $5
		for update of a, w for share of i
	)
	update declared_waits w set state = 'woken', wake_obligation_seq = due_wait.event_seq
	from due_wait where w.attempt_id = due_wait.attempt_id and w.wait_id = due_wait.wait_id
	  and w.state = 'open' and w.fact_recorded_at is not null`, project, closedEngineSessionStatuses, attemptID, waitID, at)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `update session_attempts set state = 'wanted' where attempt_id = $1`, attemptID)
	return err == nil, err
}

type EngineWaitKey struct{ AttemptID, WaitID string }

const pendingEngineWaitFact = `a.state = 'waiting' and w.state = 'open' and w.fact_recorded_at is null
	and not exists (select 1 from declared_waits prior where prior.attempt_id = w.attempt_id
	  and prior.state = 'woken' and prior.wake_fact_recorded_at is null)`

const pendingEngineWakeFact = `a.state in ('running', 'waiting') and w.state = 'woken'
	and w.delivered_at is not null and w.wake_fact_recorded_at is null`

func PendingEngineWaitFacts(ctx context.Context, tx pgx.Tx, project string) ([]EngineWaitKey, error) {
	return pendingEngineWaitFactKeys(ctx, tx, project, pendingEngineWaitFact)
}

func pendingEngineWaitFactKeys(ctx context.Context, tx pgx.Tx, project, predicate string) ([]EngineWaitKey, error) {
	rows, err := tx.Query(ctx, `select `+engineWaitKeyColumns+` `+currentEngineWaitRows+`
		where `+predicate+` order by w.declared_at, w.attempt_id`, project, closedEngineSessionStatuses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineWaitKey])
}

func ReadPendingEngineWaitFactAttempt(ctx context.Context, tx pgx.Tx, project string, key EngineWaitKey) (SessionAttempt, bool, error) {
	return readPendingEngineWaitFactAttempt(ctx, tx, project, key, pendingEngineWaitFact)
}

func ReadPendingEngineWakeFactAttempt(ctx context.Context, tx pgx.Tx, project string, key EngineWaitKey) (SessionAttempt, bool, error) {
	return readPendingEngineWaitFactAttempt(ctx, tx, project, key, pendingEngineWakeFact)
}

func readPendingEngineWaitFactAttempt(ctx context.Context, tx pgx.Tx, project string, key EngineWaitKey, predicate string) (SessionAttempt, bool, error) {
	return readSessionAttempt(tx.QueryRow(ctx, `select `+sessionAttemptColumns+` from session_attempts a
		where a.attempt_id = $3 and exists (
		  select 1 from declared_waits w join engine_issues i on `+currentOpenEngineSessionRun+`
		  where `+engineWaitKeyMatches+` and `+engineWaitAttemptMatches+` and `+predicate+`)`,
		project, closedEngineSessionStatuses, key.AttemptID, key.WaitID))
}

func MarkEngineWaitFact(ctx context.Context, tx pgx.Tx, project string, key EngineWaitKey, at time.Time) error {
	return markEngineWaitFact(ctx, tx, project, key, at, "fact_recorded_at", pendingEngineWaitFact)
}

func markEngineWaitFact(ctx context.Context, tx pgx.Tx, project string, key EngineWaitKey, at time.Time, column, predicate string) error {
	_, err := tx.Exec(ctx, `with pending as (
		select w.attempt_id, w.wait_id `+currentEngineWaitRows+`
		where `+engineWaitKeyMatches+` and `+predicate+` for update of a, w for share of i
	)
	update declared_waits w set `+column+` = $5 from pending
	where w.attempt_id = pending.attempt_id and w.wait_id = pending.wait_id and w.`+column+` is null`,
		project, closedEngineSessionStatuses, key.AttemptID, key.WaitID, at)
	return err
}

// ReadyEngineWaits lists the waits for which current rows already supply a wake condition.
// The settling transaction checks each id again so an obsolete read cannot wake a replacement.
func ReadyEngineWaits(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]EngineWaitKey, error) {
	rows, err := tx.Query(ctx, `select `+engineWaitKeyColumns+` `+currentEngineWaitRows+`
		cross join lateral (`+engineWaitObligationBasis("$3")+`) basis
		where `+acknowledgedEngineWait+` and `+engineWaitDeadline+` <= $3
		order by w.deadline, w.attempt_id`, project, closedEngineSessionStatuses, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EngineWaitKey])
}

func NextEngineWaitDeadline(ctx context.Context, tx pgx.Tx, project string, at time.Time) (*time.Time, error) {
	var deadline *time.Time
	err := tx.QueryRow(ctx, `select min(`+engineWaitDeadline+`) `+currentEngineWaitRows+`
		cross join lateral (`+engineWaitObligationBasis("$3")+`) basis
		where `+acknowledgedEngineWait, project, closedEngineSessionStatuses, at).Scan(&deadline)
	return deadline, err
}

const pendingEngineWake = `w.state = 'woken' and w.delivered_at is null
	and (a.state = 'wanted' or (w.wake_started and a.state in ('running', 'waiting')))`

func PendingEngineWakes(ctx context.Context, tx pgx.Tx, project string) ([]EngineWait, error) {
	rows, err := tx.Query(ctx, `select `+declaredWaitColumns+` from declared_waits w
		where exists (select 1 from session_attempts a join engine_issues i on `+currentOpenEngineSessionRun+`
			where `+engineWaitAttemptMatches+` and `+pendingEngineWake+`)
		order by w.declared_at, w.attempt_id`, project, closedEngineSessionStatuses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (EngineWait, error) {
		wait, _, err := readEngineWait(row)
		return wait, err
	})
}

// BeginEngineWake makes the attempt ready to accept another declaration before Envoy can start a turn.
func BeginEngineWake(ctx context.Context, tx pgx.Tx, project string, w EngineWait) (started, first bool, err error) {
	current, err := lockPendingEngineWake(ctx, tx, project, w)
	if err != nil || current == "" {
		return false, false, err
	}
	tag, err := tx.Exec(ctx, `update declared_waits set wake_started = true
		where attempt_id = $1 and wait_id = $2 and state = 'woken' and delivered_at is null`,
		w.AttemptID, w.ID)
	if err != nil || tag.RowsAffected() == 0 {
		return false, false, err
	}
	if current != SessionWanted {
		return true, false, nil
	}
	_, err = tx.Exec(ctx, `update session_attempts set state = 'running' where attempt_id = $1`, w.AttemptID)
	return err == nil, true, err
}

func lockPendingEngineWake(ctx context.Context, tx pgx.Tx, project string, w EngineWait) (string, error) {
	var state string
	err := tx.QueryRow(ctx, `select a.state `+currentEngineWaitRows+`
		where `+engineWaitKeyMatches+` and w.session_id = $5 and `+pendingEngineWake+`
		for update of a, w for share of i`,
		project, closedEngineSessionStatuses, w.AttemptID, w.ID, w.SessionID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, err
}

// RejectEngineWake restores wanted only when Envoy says the recipient did not accept this wake.
func RejectEngineWake(ctx context.Context, tx pgx.Tx, project string, w EngineWait) error {
	current, err := lockPendingEngineWake(ctx, tx, project, w)
	if err != nil || current != SessionRunning {
		return err
	}
	if _, err := tx.Exec(ctx, `update session_attempts set state = 'wanted' where attempt_id = $1`, w.AttemptID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update declared_waits set wake_started = false
		where attempt_id = $1 and wait_id = $2`, w.AttemptID, w.ID)
	return err
}

func DeliverEngineWake(ctx context.Context, tx pgx.Tx, project string, w EngineWait, at time.Time) error {
	current, err := lockPendingEngineWake(ctx, tx, project, w)
	if err != nil || (current != SessionRunning && current != SessionWaiting) {
		return err
	}
	_, err = tx.Exec(ctx, `update declared_waits set delivered_at = $3
		where attempt_id = $1 and wait_id = $2 and state = 'woken' and wake_started and delivered_at is null`,
		w.AttemptID, w.ID, at)
	return err
}

func PendingEngineWakeFacts(ctx context.Context, tx pgx.Tx, project string) ([]EngineWaitKey, error) {
	return pendingEngineWaitFactKeys(ctx, tx, project, pendingEngineWakeFact)
}

func MarkEngineWakeFact(ctx context.Context, tx pgx.Tx, project string, key EngineWaitKey, at time.Time) error {
	return markEngineWaitFact(ctx, tx, project, key, at, "wake_fact_recorded_at", pendingEngineWakeFact)
}
