package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func PutEngineWaitSignal(ctx context.Context, tx pgx.Tx, issue EngineIssue, eventType, id, sessionState string) error {
	_, err := tx.Exec(ctx, `insert into engine_wait_signals
		(project, issue_key, event_type, match_id, session_state, run_epoch, mode_epoch, event_seq)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		on conflict (project, issue_key, event_type, match_id, session_state) do update
		set run_epoch = excluded.run_epoch, mode_epoch = excluded.mode_epoch, event_seq = excluded.event_seq
		where engine_wait_signals.event_seq < excluded.event_seq
		  and (engine_wait_signals.run_epoch, engine_wait_signals.mode_epoch) <= (excluded.run_epoch, excluded.mode_epoch)`,
		issue.Project, issue.IssueKey, eventType, id, sessionState, issue.RunEpoch, issue.ModeEpoch, issue.AppliedEventSeq)
	return err
}

const engineWaitMatches = `exists (
	select 1 from jsonb_array_elements(w.ends_on) p where exists (
		select 1 from engine_wait_signals s join engine_issues i on i.issue_key = w.issue_key and i.project = s.project
		where s.event_type = p->>'type' and s.issue_key = w.issue_key
		and s.run_epoch = w.run_epoch and s.mode_epoch = w.mode_epoch
		and case when s.event_type = 'session.fact_recorded' then
			s.match_id = lower(p->>'request_id') and s.session_state = p->>'state'
			and case when s.session_state = 'running' then not exists (
				select 1 from engine_wait_signals later
				where later.project = s.project and later.issue_key = s.issue_key
				and later.event_type = s.event_type and later.match_id = s.match_id
				and later.run_epoch = s.run_epoch and later.mode_epoch = s.mode_epoch
				and later.session_state in ('starting', 'failed', 'ended', 'exhausted')
				and later.event_seq > s.event_seq
			) else s.event_seq > w.declared_event_seq end
		else s.match_id = p->>'id' and s.event_seq > w.declared_event_seq end))`
