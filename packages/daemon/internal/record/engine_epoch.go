package record

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type EngineRunStop struct {
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	Session    string      `json:"session,omitempty"`
}

func (EngineRunStop) OutboxKind() OutboxKind { return OutboxKindEngineRunStop }

// RetireEngineRuns uses the committed projection in this transaction. It writes process stops
// with the ending attempts so a restart cannot lose a stop between recording it and acting on it.
// An empty issue applies the boot snapshot to the project; an event names just its own issue.
func RetireEngineRuns(ctx context.Context, tx pgx.Tx, queue engineRequestQueue, project, issue string, at time.Time) error {
	// An upgraded store may have legacy work before the first authoritative snapshot.
	// Bind only rows that have no mapping; never assign a later epoch to an old run.
	if _, err := tx.Exec(ctx, `with bound as (
		update issues d set run_epoch = i.run_epoch from engine_issues i
		where i.project = $1 and i.issue_key = d.key and ($2 = '' or i.issue_key = $2) and d.run_epoch is null
		returning d.key, d.generation, d.run_epoch
	)
	update claims c set run_epoch = b.run_epoch from bound b
	where c.issue = b.key and c.serving_generation = b.generation and c.run_epoch is null`, project, issue); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `with attempts as (
		update session_attempts a set state = 'ended', cause = 'run_epoch_advanced', ended_at = $3
		from engine_issues i where i.project = $1 and i.issue_key = a.issue_key
		  and ($2 = '' or i.issue_key = $2) and a.run_epoch < i.run_epoch
		  and (a.state in ('wanted', 'starting', 'running', 'waiting') or a.state = 'failed')
		returning a.issue_key, a.claim_token, a.launch_generation, a.session_id
	), claims_to_stop as (
		update claims c set epoch_stop_generation = c.generation
		from engine_issues i where i.project = $1 and i.issue_key = c.issue
		  and ($2 = '' or i.issue_key = $2) and c.run_epoch < i.run_epoch
		  and c.generation > c.epoch_stop_generation and c.state not in ('queued', 'retired')
		returning c.issue, c.token, c.generation, c.session
	)
	select * from attempts union select * from claims_to_stop`, project, issue, at)
	if err != nil {
		return err
	}
	type ended struct {
		issue string
		stop  EngineRunStop
	}
	stops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ended, error) {
		var v ended
		err := row.Scan(&v.issue, &v.stop.Claim, &v.stop.Generation, &v.stop.Session)
		return v, err
	})
	if err != nil {
		return err
	}
	for _, v := range stops {
		if v.stop.Claim == "" || v.stop.Generation == 0 {
			continue
		}
		row, err := NewOutboxRow(v.issue, v.stop, at)
		if err != nil {
			return err
		}
		if _, err := queue.EnqueueID(ctx, tx, row); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update declared_waits w set state = 'superseded'
		from engine_issues i where i.project = $1 and i.issue_key = w.issue_key
		  and ($2 = '' or i.issue_key = $2) and w.run_epoch < i.run_epoch and w.state = 'open'`, project, issue); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `with stopped as (
			update engine_requests r set state = 'cancelled', answered_at = $3
			from engine_issues i where i.project = $1 and i.issue_key = r.issue_key
			  and ($2 = '' or i.issue_key = $2) and r.run_epoch < i.run_epoch and r.state = 'owed'
			returning r.outbox_id
		)
		delete from outbox o using engine_issues i
		where i.project = $1 and i.issue_key = o.issue and ($2 = '' or i.issue_key = $2)
		  and (o.run_epoch < i.run_epoch or exists (select 1 from stopped where outbox_id = o.id))`, project, issue, at)
	return err
}

// A receipt that races a stop must not look like a legacy claim with no attempt.
func EngineLaunchWasRetired(ctx context.Context, tx pgx.Tx, token, session string, generation uint64) (bool, error) {
	var ended bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from session_attempts a join engine_issues i on i.issue_key = a.issue_key
		where a.claim_token = $1 and a.launch_generation = $2 and a.session_id = $3
		  and a.run_epoch < i.run_epoch)`, token, generation, session).Scan(&ended)
	return ended, err
}
