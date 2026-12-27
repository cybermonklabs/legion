package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const (
	archiveSuperseded   = "superseded"
	archiveCancelled    = "cancelled"
	archiveNotDelivered = "not_delivered"
	archiveNoAuthority  = "no_authority"
)

const stopMarkHoldReason = "an operator's stop retired this claim before the upgrade"

const capturedStopMark = `cap.row_image->>'state' = 'retired'
	and coalesce((cap.row_image->>'retired_at_write_mark')::bigint, 0) > 0`

const tokenOfClaim = `'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role`

const tokenOfQueuedRole = `'legion-' || c.project || '-' || lower(c.issue) || '-' ||
	coalesce(o.payload->>'role', c.role)`

func tokenOfCapturedRole(rows string) string {
	return `'legion-' || c.project || '-' || lower(c.issue) || '-' ||
		coalesce(` + rows + `.row_image->'payload'->>'role', c.role)`
}

const startOfClaim = `o.kind = 'supervise' and o.payload->>'op' = 'start' and o.issue = c.issue
	and coalesce(o.payload->>'claim', ` + tokenOfQueuedRole + `) = c.token`

const capturedClaimOfToken = `select distinct on (row_image->>'token') row_image->>'token' as token, row_image
	from upgrade_captured_rows where conversion_id = $1 and relation = 'claims'
	order by row_image->>'token', version, statement`

const claimIdentityHolds = `c.tree_epoch = (cap.row_image->>'tree_epoch')::bigint
	and c.generation = (cap.row_image->>'generation')::bigint
	and c.serving_generation = (cap.row_image->>'serving_generation')::bigint
	and c.served_entry = (cap.row_image->>'served_entry')::bigint
	and c.session_run = coalesce(cap.row_image->'session_run', '{}'::jsonb)
	and (c.locator is null or coalesce(cap.row_image->'locator', 'null'::jsonb) = 'null'::jsonb
		or c.locator->>'incarnation' = cap.row_image->'locator'->>'incarnation')
	and not exists (select 1 from upgrade_captured_rows delivered
		where delivered.conversion_id = $1 and delivered.relation = 'pending_task_deliveries'
		and delivered.row_image->>'claim_token' = c.token
		and delivered.row_image->>'delivery_id' is distinct from
			(select held.delivery_id from pending_task_deliveries held where held.claim_token = c.token))`

type conversionRepairStep struct {
	name string
	run  func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error
}

func conversionRepairSteps() []conversionRepairStep {
	return []conversionRepairStep{
		{"person holds", restorePersonHolds},
		{"stop marks", restoreStopMarks},
		{"pause stops", restorePauseStops},
		{"release obligations", restoreReleaseObligations},
		{"owed resume starts", restoreOwedResumeStarts},
		{"backstop resume starts", restoreBackstopResumeStarts},
		{"translated backstop starts", restoreTranslatedStarts},
		{"claim holds", restoreClaimHolds},
		{"kept phase tasks", restoreKeptPhaseTasks},
		{"effect records", restoreEffectRecords},
		{"join-waiting tasks", recordJoinWaitTasks},
		{"undelivered notices", archiveUndeliveredNotices},
	}
}

func repairConversion(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	for _, step := range conversionRepairSteps() {
		if err := step.run(ctx, tx, c); err != nil {
			return fmt.Errorf("conversion %s restores the %s: %w", c.id, step.name, err)
		}
	}
	return nil
}

func restorePersonHolds(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with captured as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and version = $2 and relation = 'plan_tasks'
			order by row_key, statement),
		held as (select * from captured where row_image->>'state' = 'held'
			and coalesce(row_image->>'hold_reason', '') in ('', 'escalated')),
		matched as (select h.row_key, h.row_image, t.plan_version from held h
			join plan_tasks t on t.issue = h.row_image->>'issue'
				and t.generation = (h.row_image->>'generation')::bigint
				and t.task = h.row_image->>'task'
				and t.plan_version = (h.row_image->>'plan_version')::integer),
		kept as (insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for, held_at)
			select $1, m.row_image->>'issue', (m.row_image->>'generation')::bigint, m.plan_version, m.row_image->>'task',
				coalesce(m.row_image->>'hold_reason', ''),
				coalesce((select a.ask from root_asks a where a.issue = m.row_image->>'issue'
					and a.open and a.waiting_on = 'human' order by a.seq desc limit 1), ''),
				coalesce(k.held_at, (m.row_image->>'step_wait_since')::timestamptz, now())
			from matched m left join issue_holds k on k.issue = m.row_image->>'issue'
			on conflict do nothing returning 1)
		insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'plan_tasks', h.row_key, $3, h.row_image from held h
		where not exists (select 1 from matched m where m.row_key = h.row_key)
		on conflict do nothing`,
		c.id, versionObsoleteHolds, archiveSuperseded); err != nil {
		return fmt.Errorf("restore the person hold of each held task: %w", err)
	}
	if _, err := tx.Exec(ctx, `with captured as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and version = $2 and relation = 'issues'
			order by row_key, statement),
		held as (select * from captured where row_image->>'phase' = 'held'
			and coalesce(row_image->>'hold_reason', '') in ('', 'escalated')),
		matched as (select h.row_key, h.row_image from held h
			join issues i on i.key = h.row_image->>'key' and i.generation = (h.row_image->>'generation')::bigint),
		kept as (insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for, held_at)
			select $1, m.row_image->>'key', (m.row_image->>'generation')::bigint,
				coalesce((select max(v.version) from issue_plans v where v.issue = m.row_image->>'key'
					and v.generation = (m.row_image->>'generation')::bigint), 0),
				'', coalesce(m.row_image->>'hold_reason', ''),
				coalesce((select a.ask from root_asks a where a.issue = m.row_image->>'key'
					and a.open and a.waiting_on = 'human' order by a.seq desc limit 1), ''),
				coalesce(k.held_at, now())
			from matched m left join issue_holds k on k.issue = m.row_image->>'key'
			on conflict do nothing returning 1)
		insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'issues', h.row_key, $3, h.row_image from held h
		where not exists (select 1 from matched m where m.row_key = h.row_key)
		on conflict do nothing`,
		c.id, versionObsoleteHolds, archiveSuperseded); err != nil {
		return fmt.Errorf("restore the person hold of each held issue: %w", err)
	}
	return nil
}

var supersededByStopMark = `marks as (
		select distinct on (row_image->>'token') row_image->>'token' as token,
			(row_image->>'retired_at_write_mark')::bigint as mark
		from upgrade_captured_rows
		where conversion_id = $1 and version = $2 and relation = 'claims'
			and row_image->>'state' = 'retired' and coalesce((row_image->>'retired_at_write_mark')::bigint, 0) > 0
		order by row_image->>'token', statement),
	queued as (
		select distinct on (row_key) row_key, (row_image->>'id')::bigint as id,
			coalesce((row_image->>'write_mark')::bigint, 0) as mark, row_image
		from upgrade_captured_rows
		where conversion_id = $1 and version = $2 and relation = 'outbox'
		order by row_key, statement),
	superseded as (
		select m.token, q.id, q.row_image from marks m
		join claims c on c.token = m.token
		join queued q on q.mark <= m.mark and q.row_image->>'kind' = 'supervise'
			and q.row_image->'payload'->>'op' = 'start' and q.row_image->>'issue' = c.issue
			and coalesce(q.row_image->'payload'->>'claim', ` + tokenOfCapturedRole("q") + `) = c.token)`

func restoreStopMarks(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with `+supersededByStopMark+`,
		fence as (select s.token, max(s.id) as highest from superseded s group by s.token)
		update claims c set stopped_start_row = greatest(0, least(
			greatest(c.last_start_row, f.highest),
			coalesce((select min(o.id) - 1 from outbox o where `+startOfClaim+`
				and not exists (select 1 from superseded s where s.id = o.id)), 9223372036854775807)))
		from fence f where f.token = c.token`,
		c.id, versionStopRuleMarksRemoved); err != nil {
		return fmt.Errorf("fence the launches of each claim an operator stopped: %w", err)
	}
	if _, err := tx.Exec(ctx, `with `+supersededByStopMark+`
		insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'outbox', s.id::text, $3, s.row_image from superseded s
		where exists (select 1 from outbox o where o.id = s.id)
		on conflict do nothing`,
		c.id, versionStopRuleMarksRemoved, archiveSuperseded); err != nil {
		return fmt.Errorf("archive each start an operator's stop outlived: %w", err)
	}
	if _, err := tx.Exec(ctx, `with `+supersededByStopMark+`
		delete from outbox o using superseded s where o.id = s.id`,
		c.id, versionStopRuleMarksRemoved); err != nil {
		return fmt.Errorf("remove each start an operator's stop outlived: %w", err)
	}
	return nil
}

func restorePauseStops(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with cap as (`+capturedClaimOfToken+`),
		owed as (select s.id from project_pause_stops s, cap, claims c, project_pauses p
			where c.token = cap.token and s.claim = c.token and p.id = s.pause_id and p.ended_at is null
				and s.ended_as = 'stopped' and not s.launch_owed
				and cap.row_image->>'state' = 'suspended' and cap.row_image->>'suspended_by' = 'released'
				and `+claimIdentityHolds+`),
		kept as (
			insert into upgrade_captured_rows (conversion_id, version, statement, relation, row_key, row_image)
			select $1, $2, 'repair:pause-stops', 'project_pause_stops', r.id::text, to_jsonb(r)
			from project_pause_stops r join owed w on w.id = r.id
			on conflict do nothing)
		update project_pause_stops s set launch_owed = true from owed w where s.id = w.id`,
		c.id, migrations.UpgradeRepair); err != nil {
		return fmt.Errorf("owe each open pause the launch of a claim it stopped: %w", err)
	}
	return nil
}

const capturedReleases = `releases as (
		select distinct on (row_key) row_key, (row_image->>'id')::bigint as release_id, row_image
		from upgrade_captured_rows where conversion_id = $1 and relation = 'issue_releases'
		order by row_key, version, statement),
	recorded as (
		select distinct on (row_key) (row_image->>'issue_release_id')::bigint as release_id, row_image
		from upgrade_captured_rows where conversion_id = $1 and relation = 'pod_releases'
		order by row_key, version, statement),
	teardowns as (
		select distinct on (row_key) row_key, (row_image->>'id')::bigint as id, row_image
		from upgrade_captured_rows where conversion_id = $1 and relation = 'outbox'
			and row_image->>'kind' = 'issue_release'
		order by row_key, version, statement),
	staged as (
		select r.row_key, r.release_id, r.row_image,
			case when rec.release_id is not null then 'recorded'
				when coalesce((r.row_image->>'committed')::boolean, false) then 'committed'
				else 'uncommitted' end as stage,
			coalesce(rec.row_image, 'null'::jsonb) as receipt,
			coalesce((select t.row_image->'payload'->>'podUid' from teardowns t
				where t.row_image->>'issue' = r.row_image->>'issue' limit 1), '') as pod_uid
		from releases r left join recorded rec on rec.release_id = r.release_id)`

func restoreReleaseObligations(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with `+capturedReleases+`,
		stopped as (select s.release_id, s.stage, s.row_image, s.receipt, s.pod_uid, token from staged s,
			lateral jsonb_array_elements_text(coalesce(s.row_image->'suspended', '[]'::jsonb)) as token)
		insert into release_obligations (conversion_id, release_id, kind, stage, project, issue, pod_uid,
			claim_token, owed_start_row, receipt)
		select $1, s.release_id, 'idle', s.stage, $2::text, s.row_image->>'issue', s.pod_uid,
			c.token, (select min(o.id) from outbox o where `+startOfClaim+`),
			nullif(s.receipt, 'null'::jsonb)
		from stopped s join claims c on c.token = s.token`, c.id, c.project); err != nil {
		return fmt.Errorf("record what each idle release still owes: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into release_obligations (conversion_id, release_id, kind, stage,
			project, issue, pod_uid, claim_token, owed_start_row, receipt)
		select $1, (r.row_image->>'id')::bigint, 'project', 'recorded', $2::text, '', '', '',
			null, r.row_image
		from (select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and relation = 'project_releases' order by row_key, version, statement) r
		where not exists (select 1 from release_obligations o where o.conversion_id = $1
			and o.kind = 'project' and o.release_id = (r.row_image->>'id')::bigint)`,
		c.id, c.project); err != nil {
		return fmt.Errorf("record what each project release still owes: %w", err)
	}
	if _, err := tx.Exec(ctx, `with `+capturedReleases+`,
		owed as (select s.release_id, token from staged s,
			lateral jsonb_array_elements_text(coalesce(s.row_image->'suspended', '[]'::jsonb)) as token
			where s.stage in ('committed', 'recorded')),
		queued as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'supervise', c.issue,
				jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', i.tree, 'role', c.role,
					'claim', nullif(c.token, ` + tokenOfClaim + `),
					'generation', case when c.role = 'architect' and c.issue = i.tree
						and coalesce(i.tree_generation, 0) <> 0 then i.tree_generation else i.generation end)),
				0, now(), ''
			from owed w join claims c on c.token = w.token join issues i on i.key = c.issue
			where not exists (select 1 from outbox o where ` + startOfClaim + `)
			returning id, issue, payload)
		update release_obligations r set owed_start_row = q.id
		from queued q, claims c
		where r.conversion_id = $1 and r.claim_token = c.token and c.issue = q.issue
			and coalesce(q.payload->>'claim', ` + tokenOfClaim + `) = c.token and r.owed_start_row is null`,
		c.id); err != nil {
		return fmt.Errorf("owe one resume start to each role a settled release stopped: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'outbox', q.row_key, $2, q.row_image
		from (select distinct on (row_key) row_key, (row_image->>'id')::bigint as id, row_image
			from upgrade_captured_rows where conversion_id = $1 and relation = 'outbox'
				and version in ($3, $4)
				and (row_image->>'kind' in ('issue_bundle', 'issue_release')
					or (row_image->>'kind' = 'supervise' and row_image->'payload'->>'op' = 'release'))
			order by row_key, version, statement) q
		where not exists (select 1 from outbox o where o.id = q.id)
		on conflict do nothing`,
		c.id, archiveCancelled, versionIdleReleaseRemoved, versionUnownedReleaseRemoved); err != nil {
		return fmt.Errorf("archive the rows of each cancelled release: %w", err)
	}
	return nil
}

func restoreOwedResumeStarts(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with inserted as (
			select row_key::bigint as id from upgrade_inserted_rows
			where conversion_id = $1 and version = $2 and relation = 'outbox'),
		stripped as (
			select distinct on (row_key) (row_image->>'id')::bigint as id from upgrade_captured_rows
			where conversion_id = $1 and version = $2 and relation = 'outbox'
				and coalesce((row_image->'payload'->>'releaseResume')::boolean, false)
			order by row_key, statement),
		duplicates as (
			select o.id, to_jsonb(o) as row_image from inserted i
			join outbox o on o.id = i.id
			join claims c on c.issue = o.issue
				and c.token = coalesce(o.payload->>'claim', ` + tokenOfQueuedRole + `)
			where exists (select 1 from stripped s join outbox older on older.id = s.id
				where older.id < o.id and older.issue = o.issue and older.kind = 'supervise'
					and older.payload->>'op' = 'start'
					and coalesce(older.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' ||
						coalesce(older.payload->>'role', c.role)) = c.token)),
		archived as (
			insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
			select $1, 'outbox', d.id::text, $3, d.row_image from duplicates d
			on conflict do nothing returning row_key)
		delete from outbox o using duplicates d where o.id = d.id`,
		c.id, versionIdleReleaseRemoved, archiveSuperseded); err != nil {
		return fmt.Errorf("keep the older row of each resume start the upgrade queued twice: %w", err)
	}
	return nil
}

func restoreBackstopResumeStarts(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with backstops as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and relation = 'pod_wake_backstops'
				and coalesce((row_image->>'fired')::boolean, false) = false
			order by row_key, version, statement),
		owed as (select b.row_key, b.row_image, c.token from backstops b
			join claims c on c.issue = b.row_image->>'issue' and c.role = b.row_image->>'role'
			join release_obligations r on r.conversion_id = $1 and r.claim_token = c.token
				and r.release_id = (b.row_image->>'release_id')::bigint
			where not exists (select 1 from outbox o where ` + startOfClaim + `)),
		queued as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'supervise', c.issue,
				jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', i.tree, 'role', c.role,
					'claim', nullif(c.token, ` + tokenOfClaim + `),
					'generation', case when c.role = 'architect' and c.issue = i.tree
						and coalesce(i.tree_generation, 0) <> 0 then i.tree_generation else i.generation end)),
				0, (w.row_image->>'due_at')::timestamptz, ''
			from owed w join claims c on c.token = w.token join issues i on i.key = c.issue
			returning id)
		insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'pod_wake_backstops', b.row_key, $2, b.row_image from backstops b
		where not exists (select 1 from owed w where w.row_key = b.row_key)
		on conflict do nothing`,
		c.id, archiveCancelled); err != nil {
		return fmt.Errorf("turn each unfired backstop into the resume start it owes: %w", err)
	}
	return nil
}

var translatedBackstopWakes = `wakes as (
		select distinct on (row_key) row_key, (row_image->>'id')::bigint as wake_id, row_image as wake_image
		from upgrade_captured_rows
		where conversion_id = $1 and version = $2 and relation = 'outbox'
			and row_image->'payload'->>'wakeKind' = 'backstop'
		order by row_key, statement),
	owed as (select w.* from wakes w
		join claims c on c.issue = w.wake_image->>'issue'
			and c.token = coalesce(w.wake_image->'payload'->>'claim', 'legion-' || c.project || '-' ||
				lower(c.issue) || '-' || coalesce(w.wake_image->'payload'->>'role', c.role))
		left join (` + capturedClaimOfToken + `) cap on cap.token = c.token
		where c.serving_generation = coalesce((w.wake_image->'payload'->>'generation')::bigint, c.serving_generation)
			and (cap.row_image is null or (` + claimIdentityHolds + `))
			and not exists (select 1 from outbox o where ` + startOfClaim + `
				and o.payload->'obligation' is not distinct from w.wake_image->'payload'->'obligation'))`

func restoreTranslatedStarts(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	columns, err := insertableColumns(ctx, tx, "outbox")
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with `+translatedBackstopWakes+`,
		translated as (select w.wake_id, jsonb_set(w.wake_image, '{payload}',
			(w.wake_image->'payload') - 'wakeKind' - 'wakeDetail') as row_image from owed w)
		insert into outbox (`+columns.into()+`)
		select `+columns.selected("restored")+` from translated t
		cross join lateral jsonb_populate_record(null::outbox, t.row_image) as restored
		where not exists (select 1 from outbox o where o.id = t.wake_id)`,
		c.id, versionBackstopWakesRemoved); err != nil {
		return fmt.Errorf("translate each still-owed backstop wake into a supported start: %w", err)
	}
	if _, err := tx.Exec(ctx, `with `+translatedBackstopWakes+`
		insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'outbox', w.row_key, $3, w.wake_image from wakes w
		where not exists (select 1 from owed o where o.row_key = w.row_key)
		on conflict do nothing`,
		c.id, versionBackstopWakesRemoved, archiveSuperseded); err != nil {
		return fmt.Errorf("archive each backstop wake no claim still owes: %w", err)
	}
	return nil
}

func restoreClaimHolds(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with cap as (`+capturedClaimOfToken+`)
		insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
			claim_generation, issue_generation, session, incarnation, run_key, entry, delivery_id,
			owed_start_row, reason, held_at)
		select $1, c.token, cap.row_image->>'suspended_by', $2::text, c.tree, c.issue, c.role, c.tree_epoch,
			c.generation, c.serving_generation, c.session,
			coalesce(cap.row_image->'locator'->>'incarnation', ''),
			coalesce(cap.row_image->'session_run', '{}'::jsonb), c.served_entry,
			(select d.delivery_id from pending_task_deliveries d where d.claim_token = c.token),
			(select min(o.id) from outbox o where `+startOfClaim+`),
			'', coalesce((cap.row_image->>'stopped_at')::timestamptz, now())
		from cap join claims c on c.token = cap.token
		where cap.row_image->>'state' = 'suspended'
			and cap.row_image->>'suspended_by' in ('operator', 'controller')
			and `+claimIdentityHolds+`
		on conflict do nothing`, c.id, c.project); err != nil {
		return fmt.Errorf("restore the hold of each claim an operator or a controller stopped: %w", err)
	}
	if _, err := tx.Exec(ctx, `with cap as (`+capturedClaimOfToken+`)
		insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
			claim_generation, issue_generation, session, incarnation, run_key, entry, delivery_id,
			owed_start_row, reason, held_at)
		select $1, c.token, 'operator', $3::text, c.tree, c.issue, c.role, c.tree_epoch,
			c.generation, c.serving_generation, c.session,
			coalesce(cap.row_image->'locator'->>'incarnation', ''),
			coalesce(cap.row_image->'session_run', '{}'::jsonb), c.served_entry,
			(select d.delivery_id from pending_task_deliveries d where d.claim_token = c.token),
			(select min(o.id) from outbox o where `+startOfClaim+`),
			$2, coalesce((cap.row_image->>'stopped_at')::timestamptz, now())
		from cap join claims c on c.token = cap.token
		where `+capturedStopMark+`
			and `+claimIdentityHolds+`
		on conflict do nothing`, c.id, stopMarkHoldReason, c.project); err != nil {
		return fmt.Errorf("restore the hold of each claim an operator's stop retired: %w", err)
	}
	if _, err := tx.Exec(ctx, `with cap as (`+capturedClaimOfToken+`)
		insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'claims', cap.token,
			case when cap.row_image->>'state' = 'suspended'
				and cap.row_image->>'suspended_by' in ('', 'unknown') then $2 else $3 end, cap.row_image
		from cap
		where (cap.row_image->>'state' = 'suspended'
			and (cap.row_image->>'suspended_by' in ('', 'unknown')
				or (cap.row_image->>'suspended_by' in ('operator', 'controller')
					and not exists (select 1 from claim_holds h
						where h.conversion_id = $1 and h.token = cap.token)))
			or `+capturedStopMark+`
				and not exists (select 1 from claim_holds h
					where h.conversion_id = $1 and h.token = cap.token))
		on conflict do nothing`,
		c.id, archiveNoAuthority, archiveSuperseded); err != nil {
		return fmt.Errorf("archive each captured stop that becomes no hold: %w", err)
	}
	return nil
}

func restoreKeptPhaseTasks(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `update claims c set end_kept_task = true
		where c.state = 'queued' and not c.end_kept_task
			and exists (select 1 from pending_task_deliveries d where d.claim_token = c.token)
			and (exists (select 1 from claim_holds h where h.conversion_id = $1 and h.token = c.token
					and h.consumed_at is null)
				or exists (select 1 from release_obligations r where r.conversion_id = $1
					and r.claim_token = c.token and r.settled_at is null)
				or exists (select 1 from project_pause_stops s join project_pauses p on p.id = s.pause_id
					where s.claim = c.token and p.ended_at is null))
			and not exists (select 1 from upgrade_captured_rows delivered
				where delivered.conversion_id = $1 and delivered.relation = 'pending_task_deliveries'
					and delivered.row_image->>'claim_token' = c.token
					and delivered.row_image->>'delivery_id' is distinct from
						(select d.delivery_id from pending_task_deliveries d where d.claim_token = c.token))`,
		c.id); err != nil {
		return fmt.Errorf("keep the phase task of each held, paused or released claim: %w", err)
	}
	return nil
}

func restoreEffectRecords(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `with cap as (`+capturedClaimOfToken+`),
		leased as (select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and version = $2 and relation = 'outbox'
				and row_image->'payload'->>'op' = 'suspend' and coalesce(row_image->>'lease_token', '') <> ''
			order by row_key, statement)
		insert into effect_reconciliations (conversion_id, operation, project, issue, claim_token, incarnation,
			outbox_row, lease_token, lease_until, attempts, next_at, payload, reason)
		select $1, 'suspend', $3::text, c.issue, c.token,
			coalesce(cap.row_image->'locator'->>'incarnation', ''),
			(q.row_image->>'id')::bigint, q.row_image->>'lease_token', (q.row_image->>'lease_until')::timestamptz,
			(q.row_image->>'attempts')::integer, (q.row_image->>'next_at')::timestamptz, q.row_image->'payload',
			'the old executor may have ended this incarnation before its lease expired'
		from leased q
		join claims c on c.issue = q.row_image->>'issue'
			and c.token = coalesce(q.row_image->'payload'->>'claim', `+tokenOfCapturedRole("q")+`)
		left join cap on cap.token = c.token`,
		c.id, versionClaimSuspensionRemoved, c.project); err != nil {
		return fmt.Errorf("record each leased session end the old executor may have sent: %w", err)
	}
	if _, err := tx.Exec(ctx, `with cap as (`+capturedClaimOfToken+`),
		stops as (select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and relation = 'outbox'
				and row_image->>'kind' = 'supervise' and row_image->'payload'->>'op' = 'release'
				and coalesce(row_image->>'lease_token', '') <> ''
			order by row_key, version, statement)
		insert into effect_reconciliations (conversion_id, operation, project, issue, claim_token, incarnation,
			outbox_row, lease_token, lease_until, attempts, next_at, payload, reason)
		select $1, 'suspend', $2::text, c.issue, c.token,
			coalesce(cap.row_image->'locator'->>'incarnation', ''),
			(q.row_image->>'id')::bigint, q.row_image->>'lease_token', (q.row_image->>'lease_until')::timestamptz,
			(q.row_image->>'attempts')::integer, (q.row_image->>'next_at')::timestamptz, q.row_image->'payload',
			'the old executor may have stopped this role for a release before its lease expired'
		from stops q
		join claims c on c.issue = q.row_image->>'issue'
			and c.token = coalesce(q.row_image->'payload'->>'claim', `+tokenOfCapturedRole("q")+`)
		left join cap on cap.token = c.token
		where not exists (select 1 from outbox o where o.id = (q.row_image->>'id')::bigint)`,
		c.id, c.project); err != nil {
		return fmt.Errorf("record each leased role stop the old executor may have sent: %w", err)
	}
	if _, err := tx.Exec(ctx, `with uncertain as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and version = $2 and relation = 'claims'
				and row_image->>'state' = 'launch_uncertain'
			order by row_key, statement)
		insert into effect_reconciliations (conversion_id, operation, project, issue, claim_token, incarnation, reason)
		select $1, 'launch_uncertain', $3::text, c.issue, c.token,
			coalesce(u.row_image->'locator'->>'incarnation', ''),
			'the launch of this incarnation was uncertain when the upgrade ran'
		from uncertain u join claims c on c.token = u.row_image->>'token'`,
		c.id, versionClaimsOver, c.project); err != nil {
		return fmt.Errorf("record each uncertain launch: %w", err)
	}
	if _, err := tx.Exec(ctx, `with teardowns as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and relation = 'outbox' and row_image->>'kind' = 'issue_release'
			order by row_key, version, statement)
		insert into effect_reconciliations (conversion_id, operation, project, issue, outbox_row, lease_token,
			lease_until, attempts, next_at, payload, release_id, pod_uid, reason)
		select $1, 'release_teardown', $2::text, t.row_image->>'issue',
			(t.row_image->>'id')::bigint, t.row_image->>'lease_token', (t.row_image->>'lease_until')::timestamptz,
			(t.row_image->>'attempts')::integer, (t.row_image->>'next_at')::timestamptz, t.row_image->'payload',
			(select r.release_id from release_obligations r where r.conversion_id = $1
				and r.issue = t.row_image->>'issue' limit 1),
			coalesce(t.row_image->'payload'->>'podUid', ''),
			'the teardown of this release may have been sent before the upgrade ran'
		from teardowns t
		where coalesce(t.row_image->>'lease_token', '') <> ''
			or exists (select 1 from upgrade_captured_rows p where p.conversion_id = $1
				and p.relation = 'pod_releases' and p.row_image->>'issue' = t.row_image->>'issue')`,
		c.id, c.project); err != nil {
		return fmt.Errorf("record each release teardown that may have been sent: %w", err)
	}
	if _, err := tx.Exec(ctx, `with reads as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and relation = 'outbox'
				and row_image->>'kind' in ('issue_bundle', 'workspace_remove')
				and coalesce(row_image->>'lease_token', '') <> ''
			order by row_key, version, statement)
		insert into effect_reconciliations (conversion_id, operation, project, issue, outbox_row, lease_token,
			lease_until, attempts, next_at, payload, reason)
		select $1, 'workspace_removal', $2::text, k.row_image->>'issue',
			(k.row_image->>'id')::bigint, k.row_image->>'lease_token', (k.row_image->>'lease_until')::timestamptz,
			(k.row_image->>'attempts')::integer, (k.row_image->>'next_at')::timestamptz, k.row_image->'payload',
			'the old executor held this workspace read or removal under a lease when the upgrade ran'
		from reads k where not exists (select 1 from outbox o where o.id = (k.row_image->>'id')::bigint)`,
		c.id, c.project); err != nil {
		return fmt.Errorf("record each leased workspace read the upgrade removed: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into effect_reconciliations (conversion_id, operation, project, issue,
			claim_token, outbox_row, lease_token, lease_until, attempts, next_at, payload, reason)
		select $1, 'supervise_start', $2::text, a.row_image->>'issue',
			coalesce(a.row_image->'payload'->>'claim', ''), (a.row_image->>'id')::bigint,
			a.row_image->>'lease_token', (a.row_image->>'lease_until')::timestamptz,
			(a.row_image->>'attempts')::integer, (a.row_image->>'next_at')::timestamptz, a.row_image->'payload',
			'the old executor held this start under a lease when the upgrade removed it'
		from upgrade_archived_rows a
		where a.conversion_id = $1 and a.relation = 'outbox'
			and a.row_image->>'kind' = 'supervise' and a.row_image->'payload'->>'op' = 'start'
			and coalesce(a.row_image->>'lease_token', '') <> ''`,
		c.id, c.project); err != nil {
		return fmt.Errorf("record each leased start the upgrade removed: %w", err)
	}
	return nil
}

func recordJoinWaitTasks(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	var archived bool
	if err := tx.QueryRow(ctx, `select to_regclass('task_branch_rows_removed') is not null`).Scan(&archived); err != nil {
		return fmt.Errorf("read whether the task preparation archive stands: %w", err)
	}
	if !archived {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into upgrade_join_wait_tasks (conversion_id, issue, generation, task, archived_row)
		select $1, t.issue, t.generation, t.task, min(b.id)
		from task_branch_rows_removed b
		join plan_tasks t on t.issue = b.issue and t.task = b.payload->>'task'
			and t.generation::text = b.payload->>'generation' and t.join_attempt::text = b.payload->>'attempt'
		join issues i on i.key = t.issue and i.generation = t.generation
		where t.state = 'running' and t.step_wait = 'join'
			and not exists (select 1 from outbox o where o.id = b.id)
		group by t.issue, t.generation, t.task
		on conflict do nothing`, c.id); err != nil {
		return fmt.Errorf("record each task whose saved start waited for its join: %w", err)
	}
	return nil
}

func archiveUndeliveredNotices(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	if _, err := tx.Exec(ctx, `insert into upgrade_archived_rows (conversion_id, relation, row_key, reason, row_image)
		select $1, 'outbox', n.row_key, $3, n.row_image
		from (select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1 and version = $2 and relation = 'outbox'
			order by row_key, statement) n
		where not exists (select 1 from outbox o where o.id = (n.row_image->>'id')::bigint)
		on conflict do nothing`,
		c.id, versionControllerNoticesDropped, archiveNotDelivered); err != nil {
		return fmt.Errorf("list each controller notice the upgrade does not deliver: %w", err)
	}
	return nil
}

type insertColumns []string

func (c insertColumns) into() string {
	named := make([]string, 0, len(c))
	for _, column := range c {
		named = append(named, pgx.Identifier{column}.Sanitize())
	}
	return strings.Join(named, ", ")
}

func (c insertColumns) selected(from string) string {
	named := make([]string, 0, len(c))
	for _, column := range c {
		named = append(named, pgx.Identifier{from, column}.Sanitize())
	}
	return strings.Join(named, ", ")
}

func insertableColumns(ctx context.Context, tx *pg.MigrationTx, relation string) (insertColumns, error) {
	rows, err := tx.Query(ctx, `select column_name from information_schema.columns
		where table_schema = current_schema() and table_name = $1 and is_generated = 'NEVER'
			and not (is_identity = 'YES' and identity_generation = 'ALWAYS')
		order by ordinal_position`, relation)
	if err != nil {
		return nil, fmt.Errorf("read the columns of %s: %w", relation, err)
	}
	defer rows.Close()
	var columns insertColumns
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, fmt.Errorf("read a column name of %s: %w", relation, err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the columns of %s: %w", relation, err)
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("%s has no column a restore can write", relation)
	}
	return columns, nil
}

const checkPauseScope = "a pause the controller ran under holds the controller"

type conversionCheck struct {
	name  string
	sql   string
	named bool
}

func conversionChecks() []conversionCheck {
	return []conversionCheck{
		{
			name: "two current runs claim one attempt",
			sql: `select c.issue || ' ' || c.role || ' at generation ' || c.serving_generation::text
				from claims c where c.locator is not null and c.state in ('launching', 'shim_connected',
					'registered', 'ready', 'working', 'idle')
				group by c.issue, c.role, c.serving_generation
				having count(distinct c.locator->>'incarnation') > 1`,
		},
		{
			name: `two current deliveries claim one attempt`,
			sql: `select d.delivery_id from pending_task_deliveries d
				group by d.delivery_id having count(*) > 1`,
		},
		{
			name: "a captured hold stands on a claim working under another incarnation",
			sql: `with cap as (` + capturedClaimOfToken + `)
				select c.token || ' works as ' || coalesce(c.locator->>'incarnation', '')
				from cap join claims c on c.token = cap.token
				where cap.row_image->>'state' = 'suspended'
					and cap.row_image->>'suspended_by' in ('operator', 'controller')
					and c.state = 'working' and c.locator is not null
					and coalesce(cap.row_image->'locator'->>'incarnation', '') <> ''
					and c.locator->>'incarnation' <> cap.row_image->'locator'->>'incarnation'`,
			named: true,
		},
		{
			name: "a captured stop became neither a hold nor an archived row",
			sql: `with cap as (` + capturedClaimOfToken + `)
				select cap.token from cap
				where (cap.row_image->>'state' = 'suspended'
					and cap.row_image->>'suspended_by' in ('operator', 'controller', '', 'unknown')
					or ` + capturedStopMark + `)
					and not exists (select 1 from claim_holds h where h.conversion_id = $1 and h.token = cap.token)
					and not exists (select 1 from upgrade_archived_rows a where a.conversion_id = $1
						and a.relation = 'claims' and a.row_key = cap.token)`,
			named: true,
		},
		{
			name: checkPauseScope,
			sql: `select p.id::text from project_pauses p
				where p.holds_controller and not exists (select 1 from project_pause_stops s
					where s.pause_id = p.id and s.issue = '' and s.role = 'controller')`,
		},
	}
}

func verifyConversion(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion) error {
	for _, check := range conversionChecks() {
		if check.name == checkPauseScope && c.recorded[int(versionPauseStopsOfTheController)] {
			continue
		}
		found, err := conversionCheckFinds(ctx, tx, check, c)
		if err != nil {
			return err
		}
		if len(found) > 0 {
			return fmt.Errorf("conversion %s refuses: %s: %s", c.id, check.name, strings.Join(found, "; "))
		}
	}
	return nil
}

func conversionCheckFinds(ctx context.Context, tx *pg.MigrationTx, check conversionCheck,
	c *upgradeConversion) ([]string, error) {
	var args []any
	if check.named {
		args = append(args, c.id)
	}
	rows, err := tx.Query(ctx, check.sql, args...)
	if err != nil {
		return nil, fmt.Errorf("conversion %s checks whether %s: %w", c.id, check.name, err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			return nil, fmt.Errorf("conversion %s reads what %s: %w", c.id, check.name, err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversion %s checks whether %s: %w", c.id, check.name, err)
	}
	return found, nil
}
