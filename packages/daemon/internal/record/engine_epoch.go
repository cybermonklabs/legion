package record

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type EngineRunStop struct {
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	Session    string      `json:"session,omitempty"`
}

func (EngineRunStop) OutboxKind() OutboxKind { return OutboxKindEngineRunStop }

const a1CloseKeepsClaim = `coalesce(
	i.mode = 'a1' and i.status = 'done' and i.a1_close_epoch = i.run_epoch
	and c.run_epoch = i.run_epoch - 1 and exists (
		select 1 from issues d where d.key = c.issue and d.run_epoch = c.run_epoch and (
			(d.key = d.tree and d.linger_until is not null and c.role = 'architect')
			or exists (select 1 from run_retros r where r.issue = d.key and r.generation = d.generation
				and r.agent = c.token and r.opened_at is not null and r.ended_at is null)
		)
	), false)`

// RetireEngineRuns uses the committed projection in this transaction. It writes process stops
// with the ending attempts so a restart cannot lose a stop between recording it and acting on it.
// An empty issue applies the boot snapshot to the project; an event names just its own issue.
func RetireEngineRuns(ctx context.Context, tx pgx.Tx, queue engineRequestQueue, project, issue string, at time.Time, wake ...func(string)) error {
	if _, err := tx.Exec(ctx, `with bound as (
		update issues d set run_epoch = i.run_epoch from engine_issues i
		where i.project = $1 and i.issue_key = d.key and ($2 = '' or i.issue_key = $2) and d.run_epoch is null
		  and (i.revision = d.last_dispatch_seq or (i.run_epoch = 1 and i.revision >= d.last_dispatch_seq)
		       or ($2 = '' and i.revision >= d.last_dispatch_seq))
		returning d.key, d.generation, d.tree_generation, d.run_epoch
	)
	update claims c set run_epoch = b.run_epoch from bound b
	where c.issue = b.key and (c.serving_generation in (b.generation, b.tree_generation) or c.serving_generation = 0)
	  and c.run_epoch is null and b.run_epoch = 1`, project, issue); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update outbox o set run_epoch = case
		when i.run_epoch = 1 or i.revision = o.run_revision then i.run_epoch else 0 end
	from engine_issues i join issues d on d.key = i.issue_key and d.run_epoch = i.run_epoch
	where i.project = $1 and ($2 = '' or i.issue_key = $2) and o.issue = i.issue_key
	  and o.run_scoped and o.run_epoch is null and coalesce(o.run_revision, 0) <= i.revision
	  and o.run_generation in (d.generation, d.tree_generation)`, project, issue); err != nil {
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
		  and ($2 = '' or i.issue_key = $2)
		  and coalesce(c.run_epoch, case when i.mode = 'a1' and i.run_epoch = 1 then 1 else 0 end) < i.run_epoch
		  and not exists (select 1 from session_attempts a where a.claim_token = c.token
		      and a.launch_generation = c.generation and a.run_epoch = i.run_epoch and a.mode_epoch = i.mode_epoch
		      and a.state in ('starting', 'running', 'waiting'))
		  and not `+a1CloseKeepsClaim+`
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
		if len(wake) != 0 {
			pg.OnCommit(ctx, func() { wake[0](v.issue) })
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
		  and ((o.run_scoped and o.run_epoch < i.run_epoch and not (`+outboxCurrentInProjection+`))
		       or exists (select 1 from stopped where outbox_id = o.id))`, project, issue, at)
	return err
}

// A receipt that races a stop must not look like a legacy claim with no attempt.
func EngineLaunchWasRetired(ctx context.Context, tx pgx.Tx, token, session string, generation uint64) (bool, error) {
	var ended bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from session_attempts a join engine_issues i on i.issue_key = a.issue_key
		where a.claim_token = $1 and a.launch_generation = $2 and a.session_id <> '' and a.session_id = $3
		  and a.run_epoch < i.run_epoch)`, token, generation, session).Scan(&ended)
	return ended, err
}

func A1PostCloseClaimCurrent(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error) {
	var allowed bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from engine_issues i join claims c on c.issue = i.issue_key
		where i.issue_key = $1 and c.token = $2 and `+a1CloseKeepsClaim+`
	)`, issue, token).Scan(&allowed)
	return allowed, err
}

func SaveA1BacklogCursor(ctx context.Context, tx pgx.Tx, issue Issue, to phase.Phase, status string) error {
	if status != "backlog" || to != phase.Done || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	_, err := tx.Exec(ctx, `update plan_tasks p set backlog_cursor = jsonb_build_object(
			'state', state, 'stopped_reason', stopped_reason, 'hold_reason', hold_reason,
			'hold_origin_unknown', hold_origin_unknown)
		where p.issue = $1 and p.generation = $2 and p.backlog_cursor is null
		  and exists (select 1 from engine_issues e where e.issue_key = p.issue and e.mode = 'a1')`, issue.Key, issue.Generation)
	return err
}

func restoreA1BacklogCursor(ctx context.Context, tx pgx.Tx, issue string, oldGeneration, generation uint64) error {
	_, err := tx.Exec(ctx, `update plan_tasks next set state = previous.backlog_cursor->>'state',
			stopped_reason = previous.backlog_cursor->>'stopped_reason', hold_reason = previous.backlog_cursor->>'hold_reason',
			hold_origin_unknown = (previous.backlog_cursor->>'hold_origin_unknown')::boolean
		from plan_tasks previous
		where next.issue = $1 and next.generation = $3
		  and previous.issue = next.issue and previous.generation = $2 and previous.task = next.task
		  and previous.backlog_cursor is not null`, issue, oldGeneration, generation)
	return err
}

func CarryReturningA1Backlog(ctx context.Context, tx pgx.Tx, records Store, issue Issue, revision, runEpoch int64, skipCursor bool) (bool, error) {
	if issue.DispatchStatus != "backlog" || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	var advancing, ready *bool
	if err := tx.QueryRow(ctx, `select e.run_epoch > coalesce(i.run_epoch, 0),
		e.status <> '' and e.status <> all($2::text[]) and
		(case when $3::bigint > 0 then e.run_epoch = $3 else e.revision >= $4::bigint end)
		from issues i left join engine_issues e on e.issue_key = i.key and e.mode = 'a1'
		where i.key = $1`, issue.Key, OutOfWorkflowStatuses, runEpoch, revision).Scan(&advancing, &ready); err != nil {
		return false, fmt.Errorf("read the stopped A1 run of %s: %w", issue.Key, err)
	}
	if advancing == nil {
		return false, nil
	}
	if !*advancing || !*ready {
		return false, fmt.Errorf("the Dispatch run epoch of %s has not returned from backlog", issue.Key)
	}
	if skipCursor {
		return true, nil
	}
	next := issue.Generation + 1
	if err := records.CarryPlan(ctx, tx, issue.Key, issue.Generation, next, true); err != nil {
		return false, fmt.Errorf("carry the parked A1 plan of %s: %w", issue.Key, err)
	}
	if err := restoreA1BacklogCursor(ctx, tx, issue.Key, issue.Generation, next); err != nil {
		return false, fmt.Errorf("restore the parked A1 steps of %s: %w", issue.Key, err)
	}
	return true, nil
}

func ObserveA1Close(ctx context.Context, tx pgx.Tx, fact *engineevent.IssueStatusChangedEngine) error {
	if fact.Mode != "a1" || fact.Payload.WriterKind != "daemon" || fact.Payload.Reason != "close" ||
		fact.Payload.NewStatus != DoneStatus || fact.Payload.RequestID == nil ||
		fact.Payload.PreviousRunEpoch != fact.RunEpoch-1 {
		return nil
	}
	id, err := uuid.Parse(*fact.Payload.RequestID)
	if err != nil {
		return nil
	}
	_, err = tx.Exec(ctx, `update engine_issues e set a1_close_epoch = e.run_epoch
		from status_write_ids w where e.issue_key = $1 and e.run_epoch = $2 and e.mode = 'a1'
		  and e.project = $3 and e.status = 'done' and e.revision >= $4 and e.applied_event_seq >= $5
		  and w.issue = e.issue_key and w.write_id = $6 and w.a1_close_from_epoch = $2 - 1`,
		fact.IssueKey, fact.RunEpoch, fact.Project, fact.Revision, fact.EventSeq, id)
	return err
}
