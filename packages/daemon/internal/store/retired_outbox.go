package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Store) RetireObsoleteWorkAtBoot(ctx context.Context, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	err := TransactScoped(ctx, s.pool, "retire obsolete work", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var batch pgx.Batch
		if err := retireSandboxChecks(ctx, tx, project, &batch); err != nil {
			return err
		}
		batch.Queue(`with retired as (
			delete from outbox where project = $1 and kind = 'merge_forward'
		), cleared as (
			update pull_requests as pr set merge_forward = null
			from issues as i
			where i.key = pr.issue and i.project = $1 and pr.merge_forward is not null
		)
		update outbox set payload = payload - 'mergeForward'
		where project = $1 and kind = 'phase_ended' and jsonb_typeof(payload) = 'object' and payload ? 'mergeForward'`, project)
		batch.Queue(`delete from outbox where project = $1
			and (kind = 'issue_suspend' or kind = 'supervise' and payload->>'op' = 'end_session')
			and (payload ? 'turnStart' or payload ? 'podUid')`, project)
		token, err := claim.ProjectToken(project)
		if err != nil {
			return err
		}
		batch.Queue(`delete from pod_holds where project = $1`, token)
		return tx.SendBatch(ctx, &batch).Close()
	})
	if err != nil {
		return fmt.Errorf("retire %s's obsolete work at boot: %w", project, err)
	}
	return nil
}

func retireSandboxChecks(ctx context.Context, tx pgx.Tx, project string, after *pgx.Batch) error {
	var before pgx.Batch
	before.Queue(`delete from outbox where project = upper($1) and kind in ('notice', 'controller_notice')
		and payload->>'kind' in ('workspace-kept', 'workspace-taken', 'workspace-no-reader')`, project)
	before.Queue(`delete from outbox where project = upper($1) and kind = 'role_message'
		and payload->>'body' like 'The daemon did not close this issue''s pod. Its workspace holds work that no branch or tag on origin holds.%'`, project)
	before.Queue(`delete from outbox where project = upper($1) and kind in ('notice', 'controller_notice') and payload->>'kind' = 'pod-wait-held'
		and (payload->>'reason' like '%No path in the pod can read its workspace%'
			or payload->>'reason' like '%The last read of its workspace%')`, project)
	if err := tx.SendBatch(ctx, &before).Close(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, queueSandboxCheckCloses, project); err != nil {
		return err
	}
	after.Queue(retireSandboxCheckBundles, project)
	after.Queue(`update pod_holds set ended = true
		where project = lower($1) and not ended and reason in (
			'unpushed_work', 'workspace_unread', 'workspace_no_reader',
			'unowned_unpushed_work', 'unowned_workspace_unread', 'unowned_workspace_no_reader'
		)`, project)
	after.Queue(`update pod_replacements
		set record = record - array['at', 'role', 'head', 'changed', 'commits', 'count', 'failed', 'confirmed']
		where project = lower($1) and record ?| array['at', 'role', 'head', 'changed', 'commits', 'count', 'failed', 'confirmed']`, project)
	return nil
}

const retireSandboxCheckBundles = `delete from outbox where project = upper($1) and kind = 'issue_bundle'`

const queueSandboxCheckCloses = `with closes as (
	select id, issue, lower(project) as project, payload,
		nullif(payload->>'podUid', '') as pod_uid,
		coalesce(payload->>'turnStart', '0001-01-01T00:00:00Z') as turn_start
	from outbox b
	where b.project = upper($1) and kind = 'issue_bundle'
		and (coalesce((payload->>'close')::boolean, false)
			or coalesce(jsonb_array_length(payload->'closeRoles'), 0) > 0)
		and not exists (
			select 1 from outbox w where w.issue = b.issue and w.project = b.project
				and w.kind in ('supervise', 'notice', 'phase_ended', 'hook_prompt', 'cap_prompt', 'update_ask',
					'merge_queue_read', 'merge_queue_removal', 'conflict_confirm', 'merge_forward',
					'pull_request_link_read', 'pull_request_branch_read', 'agent_message')
				and not (w.kind = 'supervise' and coalesce(w.payload->>'news', '') = 'true')
				and not (w.kind = 'supervise' and w.payload->>'op' = 'start' and (
					w.awaits_pod_since is not null or (
						coalesce(w.payload->>'needsSlot', '') = 'true'
						and not exists (select 1 from slots s where s.issue = w.issue))))
				and not (w.kind in ('hook_prompt', 'cap_prompt', 'phase_ended') and not exists (
					select 1 from claims c where c.issue = w.issue and c.project = lower(w.project)
						and c.token = coalesce(w.payload->>'claim',
							'legion-' || c.project || '-' || lower(w.issue) || '-' || (w.payload->>'role'))
						and c.state not in ('queued', 'failed')))
		)
		and not exists (
			select 1 from production_checks p where p.issue = b.issue and p.closed_at is null and p.look_open
		)
		and not exists (
			select 1 from run_retros rr where rr.issue = b.issue and rr.opened_at is not null and rr.ended_at is null
		)
		and not exists (
			select 1 from project_pauses p where p.project = b.project and p.ended_at is null
		)
		and not exists (
			select 1 from claims c left join pending_task_deliveries d on d.claim_token = c.token
			where c.issue = b.issue and c.project = lower(b.project) and c.state not in ('queued', 'failed')
				and (c.activity_background or c.activity_at is null
					or c.activity_at < greatest(d.delivered_at, d.confirmed_at))
		)
		and not exists (
			select 1 from outbox s where s.issue = b.issue and s.project = b.project and s.kind = 'issue_suspend'
				and not exists (
					select 1 from claims c where c.issue = b.issue and c.project = lower(b.project)
						and c.state not in ('queued', 'failed')
				)
		)
), effects as (
	select b.id, b.issue, 0 as stage, c.token, 'supervise' as kind,
		jsonb_strip_nulls(jsonb_build_object(
			'op', 'end_session', 'tree', b.payload->'tree', 'role', c.role,
			'claim', nullif(c.token, 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role),
			'generation', b.payload->'generation', 'turnStart', b.turn_start, 'podUid', b.pod_uid,
			'reason', b.issue || ' left the workflow')) as payload
	from closes b
	join claims c on c.project = b.project and c.issue = b.issue and (b.payload->'closeRoles') ? c.role
	where c.state not in ('queued', 'failed') and c.locator->>'runtime' = 'sandbox'
		and (b.pod_uid is null or c.locator->'sandbox'->>'podUid' = b.pod_uid)
	union all
	select b.id, b.issue, 1, '', 'issue_suspend', jsonb_strip_nulls(jsonb_build_object(
		'tree', b.payload->'tree', 'generation', b.payload->'generation',
		'treeGeneration', b.payload->'treeGeneration', 'turnStart', b.turn_start, 'podUid', b.pod_uid))
	from closes b
)
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
select kind, issue, payload, 0, now(), '' from effects order by id, stage, token`
