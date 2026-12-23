package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func PutEngineWaitSignal(ctx context.Context, tx pgx.Tx, issue EngineIssue, eventType, id string) error {
	_, err := tx.Exec(ctx, `insert into engine_wait_signals
		(project, issue_key, event_type, match_id, run_epoch, mode_epoch, event_seq)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (project, issue_key, event_type, match_id) do update
		set run_epoch = excluded.run_epoch, mode_epoch = excluded.mode_epoch, event_seq = excluded.event_seq
		where engine_wait_signals.event_seq < excluded.event_seq`,
		issue.Project, issue.IssueKey, eventType, id, issue.RunEpoch, issue.ModeEpoch, issue.AppliedEventSeq)
	return err
}

// An existing answer already satisfies an ask wait. Child status changes, unlike answers, have no
// single terminal value, so only a change beyond the declaration's watermark ends that wait.
const engineWaitMatches = `exists (
	select 1 from jsonb_array_elements(w.ends_on) p where
	(p->>'type' = 'work.obligation_opened' and exists (
		select 1 from engine_obligations o where o.issue_key = w.issue_key and o.state = 'open'
		and (p->>'id' is null or p->>'id' = o.obligation_id::text)))
	or exists (
		select 1 from engine_wait_signals s join engine_issues i on i.issue_key = w.issue_key and i.project = s.project
		where s.event_type = p->>'type' and (
		(s.event_type = 'issue.status_changed' and s.issue_key = p->>'id' and s.match_id = ''
			and s.event_seq > w.declared_event_seq)
		or (s.event_type = 'ask.answered' and s.issue_key = w.issue_key and s.match_id = p->>'id'
			and s.run_epoch = w.run_epoch and s.mode_epoch = w.mode_epoch))))`
