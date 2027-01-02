package store

import (
	"context"
	"errors"
	"fmt"
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
=======
	"strings"
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
// RetireObsoleteWorkAtBoot drops the outbox work no daemon runs any more, and queues the ends that
// work owed, due at at, the boot's moment by the daemon's clock.
func (s *Store) RetireObsoleteWorkAtBoot(ctx context.Context, project string, at time.Time) error {
	if at.IsZero() {
		return errors.New("retire obsolete work at boot: the boot needs its moment, by the daemon's clock")
	}
=======
// retiredRowsLine is logged once a boot's retirement deletes any outbox row, with the count of
// each delete, so the log shows what an earlier daemon had queued that no one is sent.
const retiredRowsLine = "deleted obsolete outbox rows at boot"

type retiredCount struct {
	name string
	rows int64
}

func (s *Store) RetireObsoleteWorkAtBoot(ctx context.Context, project string) error {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	var deleted []retiredCount
	err := TransactScoped(ctx, s.pool, "retire obsolete work", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		deleted = deleted[:0]
		counted := func(name string) func(pgconn.CommandTag) error {
			return func(tag pgconn.CommandTag) error {
				deleted = append(deleted, retiredCount{name: name, rows: tag.RowsAffected()})
				return nil
			}
		}
		var batch pgx.Batch
		batch.Queue(`delete from outbox where project = upper($1) and kind in ('notice', 'controller_notice')
			and payload->>'kind' in ('workspace-kept', 'workspace-taken', 'workspace-no-reader')`, project).Exec(counted("workspace_notices"))
		batch.Queue(`delete from outbox where project = upper($1) and kind = 'role_message'
			and payload->>'body' like 'The daemon did not close this issue''s pod. Its workspace holds work that no branch or tag on origin holds.%'`, project).Exec(counted("unpushed_work_messages"))
		batch.Queue(`delete from outbox where project = upper($1) and kind in ('notice', 'controller_notice') and payload->>'kind' = 'pod-wait-held'
			and (payload->>'reason' like '%No path in the pod can read its workspace%'
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
				or payload->>'reason' like '%The last read of its workspace%')`, project)
		batch.Queue(queueSandboxCheckCloses, project, at.UTC())
		batch.Queue(retireSandboxCheckBundles, project)
=======
				or payload->>'reason' like '%The last read of its workspace%')`, project).Exec(counted("workspace_wait_notices"))
		batch.Queue(`delete from outbox where project = upper($1) and kind in ('notice', 'controller_notice') and payload->>'kind' = 'update-stalled'
			and (payload->>'reason' like 'The bound of the update round is past. The claims of the issue record two pods.%'
				or payload->>'reason' like 'The bound of the update round is past. The pod replacement waits for a role''s machine%')`, project).Exec(counted("two_pod_and_busy_stall_notices"))
		batch.Queue(queueSandboxCheckCloses, project)
		batch.Queue(retireSandboxCheckBundles, project).Exec(counted("issue_bundles"))
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		batch.Queue(`update pod_holds set ended = true
			where project = lower($1) and not ended and reason in (
				'unpushed_work', 'workspace_unread', 'workspace_no_reader',
				'unowned_unpushed_work', 'unowned_workspace_unread', 'unowned_workspace_no_reader'
			)`, project)
		batch.Queue(`update pod_replacements
			set record = record - array['at', 'role', 'head', 'changed', 'commits', 'count', 'failed', 'confirmed']
			where project = lower($1) and record ?| array['at', 'role', 'head', 'changed', 'commits', 'count', 'failed', 'confirmed']`, project)
		batch.Queue(`with retired as (
			delete from outbox where project = $1 and kind = 'merge_forward'
		), cleared as (
			update pull_requests as pr set merge_forward = null
			from issues as i
			where i.key = pr.issue and i.project = $1 and pr.merge_forward is not null
		)
		update outbox set payload = payload - 'mergeForward'
		where project = $1 and kind = 'phase_ended' and jsonb_typeof(payload) = 'object' and payload ? 'mergeForward'`, project)
		return tx.SendBatch(ctx, &batch).Close()
	})
	if err != nil {
		return fmt.Errorf("retire %s's obsolete work at boot: %w", project, err)
	}
	args, total := []any{"project", project}, int64(0)
	for _, d := range deleted {
		args, total = append(args, d.name, d.rows), total+d.rows
	}
	if total > 0 {
		s.pool.logger().InfoContext(ctx, retiredRowsLine, args...)
	}
	s.queueMergeReadUpgradeQuestions(ctx, strings.ToUpper(project))
	return nil
}

const mergeReadUpgradeQuestion = "Legion found a new-work request waiting for evidence of an earlier merge on %s during the upgrade. The original requester could not be identified because this upgrade keeps only the affected issue from the old merge-read record. If you still need this work, can you submit the request again on this issue?"

const unidentifiedUpgradeQuestion = "An earlier upgrade may have removed a waiting new-work request. The original requester and issue could not be identified because the old merge-read record was removed before Legion could capture the affected issue. If you still need that work, can you submit the request again on its original issue?"

func (s *Store) queueMergeReadUpgradeQuestions(ctx context.Context, project string) {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	err := TransactScoped(ctx, s.pool, "queue the legacy new-work upgrade question", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with due as (
			select event_id from processed_events
			where source = $2 and event_id <> $3 and split_part(event_id, '-', 1) = $1
			union all
			select $1 where not exists (
				select 1 from processed_events where source = $2 and event_id = $3
			) and exists (
				select 1 from schema_version v join daemon_boot b on b.project = $1 and b.started_at < v.applied_at
				where v.version = $4
			)
		), claimed as (
			insert into processed_events (source, event_id)
			select 'merge-read-upgrade-queued', event_id from due order by event_id
			on conflict (source, event_id) do nothing returning event_id
		)
		insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'dispatch_message', event_id, jsonb_build_object(
			'body', case when event_id = $1 then $5::text else format($6::text, event_id) end,
			'assignee_delivery', jsonb_build_object('project_question', event_id = $1)
		), 0, now(), '' from claimed order by event_id`, project, migrations.MergeReadUpgradeCaptureSource,
			migrations.MergeReadUpgradeCaptured, migrations.GitHubReadRowsRemoved, unidentifiedUpgradeQuestion, mergeReadUpgradeQuestion)
		return err
	})
	if err != nil {
		s.pool.logger().WarnContext(ctx, "could not queue legacy new-work upgrade questions at boot", "project", project, "error", err)
	}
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
select kind, issue, payload, 0, $2::timestamptz, '' from effects order by id, stage, token`
