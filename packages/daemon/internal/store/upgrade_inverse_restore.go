package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type inverseRestoreStep struct {
	name string
	run  func(ctx context.Context, tx *pg.MigrationTx, conversion string) error
}

func inverseRestoreSteps() []inverseRestoreStep {
	return []inverseRestoreStep{
		{"person holds", restoreHeldTasksAndIssues},
		{"suspended claims", restoreSuspendedClaims},
		{"stopped claims", restoreStoppedClaims},
		{"outbox payloads", restoreOutboxPayloads},
		{"controller notices", restoreUndeliveredNotices},
		{"write marks", restoreWriteMarks},
		{"repository records", restoreRepositoryRecords},
		{"pause records", restorePauseRecords},
		{"recreated sequences", advanceRecreatedSequences},
	}
}

func reconcileRetiredClaims(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `with cap as (`+firstCapturedClaim+`)
		delete from claims_queued_from_retired q
		where not exists (select 1 from claims c join cap on cap.token = c.token
			where c.token = q.token and `+claimUnstartedSinceCapture+`)`, conversion); err != nil {
		return err
	}
	return nil
}

const archivedTaskWriteSpent = `not exists (select 1 from issues i where i.key = a.issue
		and (not (a.payload ? 'generation') or i.generation::text = a.payload->>'generation'))
	or ((a.payload ? 'task') and not exists (select 1 from plan_tasks t where t.issue = a.issue
		and t.generation::text = a.payload->>'generation' and t.task = a.payload->>'task'
		and t.state not in ('done', 'left')))`

func filterSpentArchives(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, archive := range []string{"daemon_task_writes_removed", "task_branch_rows_removed"} {
		var held bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, archive).Scan(&held); err != nil {
			return err
		}
		if !held {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from `+pgx.Identifier{archive}.Sanitize()+` a where `+archivedTaskWriteSpent); err != nil {
			return fmt.Errorf("delete the spent rows of %s: %w", archive, err)
		}
	}
	return nil
}

const firstCapturedClaim = `select distinct on (row_key) row_key as token, row_image
	from upgrade_captured_rows where conversion_id = $1::uuid and relation = 'claims'
	order by row_key, version, statement`

const claimUnstartedSinceCapture = claimIdentityHolds + `
	and c.last_start_row = coalesce((cap.row_image->>'last_start_row')::bigint, 0)`

const heldClaimRestores = `cap.token = h.token and cap.row_image->>'state' = 'suspended'
	and c.token = h.token and h.consumed_at is null and h.conversion_id = $1::uuid and c.state = 'queued'
	and c.serving_generation = (cap.row_image->>'serving_generation')::bigint
	and (h.role = 'controller' and h.issue = '' and h.tree = '' and c.tree = h.tree
		or c.tree_epoch = h.tree_epoch and c.generation = h.claim_generation and c.served_entry is not distinct from h.entry
			and (coalesce(h.delivery_id, '') = ''
				or h.delivery_id is not distinct from (select d.delivery_id from pending_task_deliveries d where d.claim_token = c.token)))
	and (h.issue = '' or coalesce(h.issue_generation, 0) = coalesce((select i.generation from issues i where i.key = h.issue), 0))
	and (h.incarnation = '' or c.locator is null or c.locator->>'incarnation' = h.incarnation)`

const heldTaskRestores = `t.issue = h.issue and t.generation = h.generation and t.task = h.task and t.plan_version = h.plan_version
	and t.state = case when t.running_kind = '' then 'waiting' else 'running' end and t.hold_reason = ''`

func restoreHeldTasksAndIssues(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `create temporary table inverse_person_holds (issue text not null, task text not null)
		on commit drop`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with captured as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'plan_tasks'
			order by row_key, statement),
		restored as (
			update plan_tasks t set state = img.state, hold_reason = img.hold_reason, hold_origin_unknown = img.hold_origin_unknown,
				step_wait = img.step_wait, step_wait_since = img.step_wait_since, agent_wait_effect = img.agent_wait_effect
			from person_holds h, captured cap cross join lateral jsonb_populate_record(null::plan_tasks, cap.row_image) img, issues i
			where h.conversion_id = $1::uuid and h.consumed_at is null and h.task <> ''
				and cap.row_key = jsonb_build_array(h.issue, h.generation, h.task)::text
				and i.key = h.issue and i.generation = h.generation and `+heldTaskRestores+`
			returning t.issue, t.task)
		insert into inverse_person_holds (issue, task) select issue, task from restored`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("hold each task a person holds again: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_person_holds (issue, task)
		select h.issue, '' from person_holds h join issues i on i.key = h.issue and i.generation = h.generation
		where h.conversion_id = $1::uuid and h.consumed_at is null and h.task = ''`, conversion); err != nil {
		return fmt.Errorf("list each issue a person holds at its own phase: %w", err)
	}
	if _, err := tx.Exec(ctx, `with captured as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'issues'
			order by row_key, statement)
		update issues i set phase = img.phase, held_from = img.held_from, hold_reason = img.hold_reason,
			observed_step_role = img.observed_step_role
		from captured cap cross join lateral jsonb_populate_record(null::issues, cap.row_image) img
		where cap.row_key = i.key and i.generation = (cap.row_image->>'generation')::bigint
			and exists (select 1 from inverse_person_holds h where h.issue = i.key)`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("put each held issue back at the phase it was held from: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from outbox o using upgrade_inserted_rows r
		where r.conversion_id = $1::uuid and r.version = $2 and r.relation = 'outbox' and o.id::text = r.row_key
			and exists (select 1 from inverse_person_holds h where h.issue = o.issue
				and (h.task = '' or h.task = o.payload->>'planTask'))`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("delete each start the upgrade queued for a task a person holds again: %w", err)
	}
	return nil
}

const claimHoldsNotPutBack = `select count(*), coalesce(array_agg(distinct k.issue order by k.issue) filter (where k.issue <> ''), '{}')
	from inverse_chosen_suspensions k
	where k.held and not exists (select 1 from claims c where c.token = k.token and c.state = 'suspended' and c.suspended_by = k.class
		and c.stopped_at is not distinct from (k.image->>'stopped_at')::timestamptz)`

const personHoldsNotPutBack = `select count(*), coalesce(array_agg(distinct k.issue order by k.issue), '{}')
	from inverse_chosen_person_holds k
	where (k.task <> '' and not exists (select 1 from plan_tasks t
			where t.issue = k.issue and t.generation = k.generation and t.task = k.task
				and t.state::text = k.task_image->>'state' and t.hold_reason::text is not distinct from k.task_image->>'hold_reason'))
		or (k.issue_image is not null and not exists (select 1 from issues i where i.key = k.issue and i.generation = k.generation
			and i.phase::text is not distinct from k.issue_image->>'phase'
			and i.held_from::text is not distinct from k.issue_image->>'held_from'
			and i.hold_reason::text is not distinct from k.issue_image->>'hold_reason'))`

var unheldSuspensionSources = []string{"daemon", "exit", "", "unknown"}

func chooseRestores(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, statement := range []string{
		`create temporary table inverse_chosen_suspensions (token text primary key, issue text not null,
			class text not null, image jsonb not null, held boolean not null) on commit drop`,
		`create temporary table inverse_chosen_person_holds (issue text not null, generation bigint not null,
			task text not null, task_image jsonb, issue_image jsonb) on commit drop`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `insert into inverse_chosen_suspensions (token, issue, class, image, held)
		with cap as (`+firstCapturedClaim+`)
		select h.token, h.issue, h.class, cap.row_image, true from claims c, claim_holds h, cap
		where `+heldClaimRestores, conversion); err != nil {
		return fmt.Errorf("choose each claim hold the downgrade puts back: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_chosen_suspensions (token, issue, class, image, held)
		with cap as (`+firstCapturedClaim+`)
		select c.token, c.issue, cap.row_image->>'suspended_by', cap.row_image, false from claims c join cap on cap.token = c.token
		where cap.row_image->>'state' = 'suspended' and cap.row_image->>'suspended_by' = any($2::text[])
			and c.state = 'queued' and `+claimUnstartedSinceCapture+`
			and not exists (select 1 from claim_holds h where h.token = c.token and h.conversion_id = $1::uuid)`,
		conversion, unheldSuspensionSources); err != nil {
		return fmt.Errorf("choose each suspension no hold stands for that the downgrade puts back: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_chosen_person_holds (issue, generation, task, task_image, issue_image)
		with tasks as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'plan_tasks'
			order by row_key, statement),
		held_issues as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'issues'
			order by row_key, statement)
		select h.issue, h.generation, h.task, tc.row_image,
			(select ic.row_image from held_issues ic where ic.row_key = h.issue and (ic.row_image->>'generation')::bigint = h.generation)
		from person_holds h join issues i on i.key = h.issue and i.generation = h.generation
		left join tasks tc on h.task <> '' and tc.row_key = jsonb_build_array(h.issue, h.generation, h.task)::text
		where h.conversion_id = $1::uuid and h.consumed_at is null
			and (h.task = '' or exists (select 1 from plan_tasks t where tc.row_key is not null and `+heldTaskRestores+`))`,
		conversion, versionObsoleteHolds); err != nil {
		return fmt.Errorf("choose each person hold the downgrade puts back: %w", err)
	}
	return nil
}

func restoreSuspendedClaims(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `update claims c set state = 'suspended', suspended_by = k.class,
			stopped_at = (k.image->>'stopped_at')::timestamptz,
			step_suspended = coalesce((k.image->>'step_suspended')::boolean, false),
			locator = case when k.image->'locator' = 'null'::jsonb then null else k.image->'locator' end
		from inverse_chosen_suspensions k
		where c.token = k.token and c.state in ('queued', 'retired')`); err != nil {
		return fmt.Errorf("suspend again each claim a hold or a suspension the downgrade chose holds: %w", err)
	}
	if _, err := tx.Exec(ctx, `with cap as (`+firstCapturedClaim+`)
		update claims c set state = 'suspended', suspended_by = 'released',
			stopped_at = (cap.row_image->>'stopped_at')::timestamptz,
			step_suspended = coalesce((cap.row_image->>'step_suspended')::boolean, false),
			locator = case when cap.row_image->'locator' = 'null'::jsonb then null else cap.row_image->'locator' end
		from cap
		where cap.token = c.token and cap.row_image->>'state' = 'suspended' and cap.row_image->>'suspended_by' = 'released'
			and c.state = 'queued' and `+claimIdentityHolds+`
			and exists (select 1 from project_pause_stops s join project_pauses p on p.id = s.pause_id
				where s.claim = c.token and s.ended_as = 'stopped' and p.ended_at is null)`, conversion); err != nil {
		return fmt.Errorf("suspend again each claim an open pause stopped: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into pod_holds (id, project, issue, reason, detail, first_at, at, passes)
		select r.id, r.project, r.issue, r.reason, r.detail, r.first_at, r.at, r.passes
		from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::pod_holds, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'pod_holds'
			and exists (select 1 from claims c where c.issue = r.issue and c.state = 'suspended' and c.suspended_by = 'operator')
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("hold again the pod of each issue an operator suspended: %w", err)
	}
	return nil
}

func restoreStoppedClaims(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `with cap as (`+firstCapturedClaim+`)
		update claims c set retired_at_write_mark = coalesce((cap.row_image->>'retired_at_write_mark')::bigint, 0),
			stopped_at = (cap.row_image->>'stopped_at')::timestamptz
		from cap
		where cap.token = c.token and cap.row_image->>'state' = 'retired' and c.state = 'retired'
			and `+claimUnstartedSinceCapture, conversion); err != nil {
		return fmt.Errorf("put back the stop mark and the stop time of each claim retired again: %w", err)
	}
	return nil
}

var outboxPayloadStatements = []struct {
	statement string
	keys      []string
}{
	{"231252:485-512", []string{"owedEffect", "obligationGeneration", "obligation", "resendEntry", "planTask", "resumeTask", "ruleResume"}},
	{"031636:76-77", []string{"readAttestations", "heads"}},
	{"258:160", []string{"releaseResume"}},
	{"258:184", []string{"allHeads"}},
	{"258:185", []string{"readScope", "readConfirmed"}},
	{"300:18", []string{"wakeKind", "wakeDetail"}},
	{"301:53", []string{}},
	{"301:54", []string{"exitWake"}},
}

var outboxKeysWaysBackStrip = []string{"cutsTurn", "release"}

func restoreOutboxPayloads(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	statements := make([]string, 0, len(outboxPayloadStatements))
	keys := make([]string, 0, len(outboxPayloadStatements))
	for _, s := range outboxPayloadStatements {
		statements = append(statements, s.statement)
		keys = append(keys, strings.Join(s.keys, ","))
	}
	if _, err := tx.Exec(ctx, `with stripped (statement, keys) as (
			select s, case when k = '' then '{}'::text[] else string_to_array(k, ',') end
			from unnest($2::text[], $3::text[]) as u(s, k)),
		captured as (
			select u.row_key, u.version, u.statement, u.row_image, s.keys from upgrade_captured_rows u
			join stripped s on s.statement = u.statement
			where u.conversion_id = $1::uuid and u.relation = 'outbox'),
		earliest as (
			select distinct on (row_key) row_key, row_image from captured order by row_key, version, statement),
		touched as (
			select row_key, array_agg(distinct k) filter (where k is not null) || $4::text[] as keys
			from captured left join lateral unnest(captured.keys) k on true group by row_key)
		update outbox o set payload = e.row_image->'payload'
		from earliest e join touched t on t.row_key = e.row_key
		where o.id::text = e.row_key and o.kind = e.row_image->>'kind' and o.issue = e.row_image->>'issue'
			and (o.payload - t.keys) = ((e.row_image->'payload') - t.keys)`,
		conversion, statements, keys, outboxKeysWaysBackStrip); err != nil {
		return fmt.Errorf("put back the encoding of each queued row the upgrade rewrote: %w", err)
	}
	return nil
}

func restoreUndeliveredNotices(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	columns, err := insertableColumns(ctx, tx, "outbox")
	if err != nil {
		return err
	}
	columns = slices.DeleteFunc(columns, func(column string) bool { return column == "write_mark" })
	if _, err := tx.Exec(ctx, `insert into outbox (`+columns.into()+`)
		select `+columns.selected("restored")+`
		from (select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and version = $2 and relation = 'outbox' order by row_key, statement) n
		cross join lateral jsonb_populate_record(null::outbox, n.row_image) as restored
		where not exists (select 1 from outbox o where o.id = restored.id)`,
		conversion, versionControllerNoticesDropped); err != nil {
		return fmt.Errorf("queue again each controller notice the upgrade dropped: %w", err)
	}
	return nil
}

func restoreWriteMarks(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `create temporary table inverse_write_marks (id bigint primary key, mark bigint not null) on commit drop`); err != nil {
		return fmt.Errorf("make the table of write marks: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into inverse_write_marks (id, mark)
		with images as (
			select distinct on (row_key) row_key, row_image from upgrade_captured_rows
			where conversion_id = $1::uuid and relation = 'outbox' and row_image ? 'write_mark'
			order by row_key, version, statement),
		restored as (
			select o.id, (i.row_image->>'write_mark')::bigint as mark from outbox o join images i on o.id::text = i.row_key
				and o.kind = i.row_image->>'kind' and o.issue = i.row_image->>'issue'),
		base as (
			select greatest(
				coalesce((select (value->>'last_value')::bigint from upgrade_captured_values
					where conversion_id = $1::uuid and name = 'outbox_write_mark_seq'), 0),
				coalesce((select max(mark) from restored), 0),
				coalesce((select max(retired_at_write_mark) from claims), 0)) as mark)
		select id, mark from restored
		union all
		select o.id, (select mark from base) + row_number() over (order by o.id)
		from outbox o where not exists (select 1 from restored r where r.id = o.id)`, conversion); err != nil {
		return fmt.Errorf("read the write mark of each queued row: %w", err)
	}
	if _, err := tx.Exec(ctx, `update outbox o set write_mark = m.mark from inverse_write_marks m where o.id = m.id`); err != nil {
		return fmt.Errorf("put back the write mark of each queued row: %w", err)
	}
	if _, err := tx.Exec(ctx, `select setval('outbox_write_mark_seq', greatest(
			coalesce((select max(mark) from inverse_write_marks), 0),
			coalesce((select (value->>'last_value')::bigint from upgrade_captured_values
				where conversion_id = $1::uuid and name = 'outbox_write_mark_seq'), 0),
			coalesce((select max(retired_at_write_mark) from claims), 0), 1))`, conversion); err != nil {
		return fmt.Errorf("move outbox_write_mark_seq past every write mark: %w", err)
	}
	return nil
}

func restoreRepositoryRecords(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `insert into branch_refusals
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::branch_refusals, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'branch_refusals'
			and exists (select 1 from issues i where i.key = r.issue and i.generation = r.generation)
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back each branch refusal of a current generation: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into close_comments
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::close_comments, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'close_comments'
			and exists (select 1 from issues i where i.key = r.issue)
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back each close comment with its attempt: %w", err)
	}
	return nil
}

func restorePauseRecords(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	if _, err := tx.Exec(ctx, `update project_pause_stops s set launch_owed = (k.row_image->>'launch_owed')::boolean
		from upgrade_captured_rows k, project_pauses p
		where k.conversion_id = $1::uuid and k.relation = 'project_pause_stops' and k.row_key = s.id::text
			and p.id = s.pause_id and p.ended_at is null and s.ended_as = 'stopped'`, conversion); err != nil {
		return fmt.Errorf("put back what each open pause's stop owed: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into project_pause_pod_holds
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::project_pause_pod_holds, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'project_pause_pod_holds'
			and (r.ended_at is not null
				or exists (select 1 from project_pauses p where p.id = r.pause_id and p.project = r.project and p.ended_at is null))
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back the pod holds of each open pause and each pause pod hold that ended: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into pod_resumes
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::pod_resumes, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'pod_resumes' and r.closed_at is null and r.pause_id is not null
			and exists (select 1 from project_pauses p where p.id = r.pause_id and p.ended_at is null)
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back the held wakes of each open pause: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into pod_release_give_ups
		select r.* from upgrade_captured_rows k cross join lateral jsonb_populate_record(null::pod_release_give_ups, k.row_image) r
		where k.conversion_id = $1::uuid and k.relation = 'pod_release_give_ups'
		on conflict do nothing`, conversion); err != nil {
		return fmt.Errorf("put back each release give-up: %w", err)
	}
	if _, err := tx.Exec(ctx, `update pod_replacements p set pause_hold_id = (k.row_image->>'pause_hold_id')::bigint
		from upgrade_captured_rows k
		where k.conversion_id = $1::uuid and k.relation = 'pod_replacements'
			and k.row_key = jsonb_build_array(p.project, p.operation)::text and p.pause_hold_id is null
			and exists (select 1 from project_pause_pod_holds h where h.id = (k.row_image->>'pause_hold_id')::bigint)`,
		conversion); err != nil {
		return fmt.Errorf("put back the pause hold of each pod replacement: %w", err)
	}
	return nil
}

var recreatedSequences = []string{
	"issue_releases", "pod_releases", "pod_resumes", "pod_wake_backstops", "pod_release_give_ups", "project_pause_pod_holds",
}

func advanceRecreatedSequences(ctx context.Context, tx *pg.MigrationTx, conversion string) error {
	for _, relation := range recreatedSequences {
		if _, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence($2, 'id'), held) from (select greatest(
				coalesce((select max((row_image->>'id')::bigint) from upgrade_captured_rows
					where conversion_id = $1::uuid and relation = $2), 0),
				coalesce((select max(id) from `+pgx.Identifier{relation}.Sanitize()+`), 0)) as held) ids
			where held > 0`,
			conversion, relation); err != nil {
			return fmt.Errorf("move the id sequence of %s past every id the store held: %w", relation, err)
		}
	}
	return nil
}
