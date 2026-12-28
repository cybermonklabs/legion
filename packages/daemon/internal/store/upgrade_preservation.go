package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type rowCapture struct {
	version   int
	statement string
	relation  string
	where     string
	original  bool
}

var capturedRowKeys = map[string]string{
	"outbox":                                 "r.id::text",
	"claims":                                 "r.token",
	"pending_task_deliveries":                "r.claim_token",
	"issues":                                 "r.key",
	"plan_tasks":                             "jsonb_build_array(r.issue, r.generation, r.task)::text",
	"issue_holds":                            "r.issue",
	"root_asks":                              "jsonb_build_array(r.issue, r.ask)::text",
	"processed_events":                       "jsonb_build_array(r.source, r.event_id)::text",
	"branch_refusals":                        "jsonb_build_array(r.issue, r.generation)::text",
	"close_comments":                         "r.key",
	"issue_releases":                         "jsonb_build_array(r.project, r.issue)::text",
	"pod_replacements":                       "jsonb_build_array(r.project, r.operation)::text",
	"pod_resumes":                            "r.id::text",
	"pod_wake_backstops":                     "r.id::text",
	"pod_release_give_ups":                   "r.id::text",
	"project_pause_pod_holds":                "r.id::text",
	"pod_holds":                              "r.id::text",
	"project_releases":                       "r.id::text",
	"claims_release_stopped_from_suspension": "r.token",
	"issue_release_worker_sessions":          "jsonb_build_array(r.issue_release_id, r.claim)::text",
	"pod_releases":                           "r.id::text",
}

const obsoleteHoldIssues = `(select i.key as issue, i.generation,
    i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children', 'plan-sinks') as held_copy
  from issues i
  where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
    and (i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children', 'plan-sinks')
      or exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
        and t.state = 'held' and t.hold_reason in ('', 'escalated', 'children'))))`

const personHeldIssues = `(select i.key as issue from issues i
  where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
    and (i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated')
      or exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
        and t.state = 'held' and t.hold_reason in ('', 'escalated'))))`

const uncommittedIdleReleaseRow = `(exists (select 1 from issue_releases m
    where r.issue = m.issue and r.id between m.first_row and m.last_row
      and m.kind <> 'unowned' and not m.committed
      and not exists (select 1 from pod_releases p where p.issue_release_id = m.id))
  and (r.kind in ('issue_bundle', 'issue_release') or (r.kind = 'supervise' and r.payload->>'op' = 'release')))`

const idleReleaseNotCommitted = `(r.kind <> 'unowned' and not r.committed
  and not exists (select 1 from pod_releases p where p.issue_release_id = r.id))`

const claimImage = `to_jsonb(r) - 'boot_token_hash' - 'capability_hash' - 'terminal_capability_hash'`

var claimImageRows = map[string]string{
	"claims":                  "c.token, c.image from upgrade_claim_images c",
	"pending_task_deliveries": "r.claim_token, to_jsonb(r) from pending_task_deliveries r join upgrade_claim_images c on c.token = r.claim_token",
}

var rowCaptures = []rowCapture{
	{version: 20261223231252, statement: "231252:485-512", relation: "outbox",
		where: "r.kind = 'supervise' and r.payload->>'op' = 'start' and exists (select 1 from " + obsoleteHoldIssues + " h where h.issue = r.issue)"},
	{version: 20261223231252, statement: "231252:543-545", relation: "plan_tasks",
		where: "r.state = 'held' and r.hold_reason in ('', 'escalated', 'children') and exists (select 1 from " + obsoleteHoldIssues +
			" h where h.issue = r.issue and h.generation = r.generation)"},
	{version: 20261223231252, statement: "231252:582-587", relation: "issues",
		where: "exists (select 1 from " + obsoleteHoldIssues + ` h where h.issue = r.key and h.generation = r.generation
    and (h.held_copy or r.phase in ('held', 'awaiting_children', 'planning', 'implementing', 'testing', 'reviewing', 'step',
      'accepting', 'retro', 'merging')))`},
	{version: 20261223231252, statement: "231252:543-587", relation: "issue_holds",
		where: "exists (select 1 from " + personHeldIssues + " h where h.issue = r.issue)"},
	{version: 20261223231252, statement: "231252:543-587", relation: "root_asks",
		where: "r.open and exists (select 1 from " + personHeldIssues + " h where h.issue = r.issue)"},
	{version: 20261223231252, statement: "231252:591", relation: "outbox",
		where: "r.kind = 'notice' and r.payload->>'kind' in ('resting-root', 'retro-held')"},
	{version: 20261223231252, statement: "231252:595", relation: "processed_events",
		where: "r.source = 'sinks-held-worker-lost'"},

	{version: 20261224031636, statement: "031636:76-77", relation: "outbox",
		where: "r.kind = 'task_branch' and r.payload->>'readAttestations' = 'true'"},
	{version: 20261224031636, statement: "031636:88-92", relation: "outbox",
		where: `r.kind = 'task_branch' and r.payload->>'readAttestations' is distinct from 'true'
  and not exists (select 1 from plan_tasks t
    where t.issue = r.issue and t.generation::text = r.payload->>'generation' and t.task = r.payload->>'task'
      and not exists (select 1 from plan_steps s
        where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.type = 'implementation'))`},
	{version: 20261224031636, statement: "031636:94-95", relation: "outbox",
		where: `r.kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
  or (r.kind in ('notice', 'controller_notice') and r.payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'))`},
	{version: 20261224031636, statement: "031636:97", relation: "branch_refusals", where: "true"},
	{version: 20261224031636, statement: "031636:98", relation: "close_comments", where: "true"},

	{version: 20261224031758, statement: "031758:45", relation: "outbox", where: "r.kind = 'task_branch'"},

	{version: 20261225235258, statement: "258:155-159", relation: "outbox", where: uncommittedIdleReleaseRow},
	{version: 20261225235258, statement: "258:160", relation: "outbox",
		where: "r.kind = 'supervise' and (r.payload ? 'releaseResume') and not " + uncommittedIdleReleaseRow},
	{version: 20261225235258, statement: "258:178", relation: "claims", where: "c.image->>'suspended_by' = 'released'", original: true},
	{version: 20261225235258, statement: "258:183", relation: "outbox",
		where: "r.kind = 'supervise' and r.payload->>'op' = 'release' and not " + uncommittedIdleReleaseRow},
	{version: 20261225235258, statement: "258:184", relation: "outbox",
		where: "r.kind = 'issue_bundle' and (r.payload ? 'allHeads') and not " + uncommittedIdleReleaseRow},
	{version: 20261225235258, statement: "258:185", relation: "outbox",
		where: "r.kind = 'issue_release' and (r.payload ? 'readScope' or r.payload ? 'readConfirmed') and not " + uncommittedIdleReleaseRow},
	{version: 20261225235258, statement: "258:186-187", relation: "issue_releases", where: idleReleaseNotCommitted},
	{version: 20261225235258, statement: "258:186-187", relation: "issue_release_worker_sessions",
		where: "r.issue_release_id in (select r.id from issue_releases r where " + idleReleaseNotCommitted + ")"},
	{version: 20261225235258, statement: "258:189", relation: "issue_releases",
		where: "(r.wake_row <> 0 or r.suspended <> '{}') and not " + idleReleaseNotCommitted},
	{version: 20261225235258, statement: "258:190", relation: "pod_replacements", where: "r.pause_hold_id is not null"},
	{version: 20261225235258, statement: "258:192", relation: "pod_resumes", where: "r.closed_at is null"},
	{version: 20261225235258, statement: "258:194", relation: "pod_wake_backstops", where: "not r.fired"},
	{version: 20261225235258, statement: "258:196", relation: "pod_release_give_ups", where: "true"},
	{version: 20261225235258, statement: "258:197", relation: "project_pause_pod_holds",
		where: "r.ended_at is null or (r.ended_why = 'deleted' and exists (select 1 from project_pause_stops s where s.issue = r.issue))"},

	{version: 20261225235259, statement: "259:33", relation: "claims", where: "c.image->>'suspended_by' in ('operator', 'controller')", original: true},
	{version: 20261225235259, statement: "259:38", relation: "pod_holds", where: "r.reason = 'unowned_operator_suspended'"},
	{version: 20261225235259, statement: "259:40", relation: "claims", where: "c.image->>'stopped_at' is not null", original: true},

	{version: 20261225235300, statement: "300:18", relation: "outbox", where: "r.kind = 'supervise' and r.payload->>'wakeKind' = 'backstop'"},

	{version: 20261225235301, statement: "301:52", relation: "claims", where: "c.image->>'state' = 'suspended'", original: true},
	{version: 20261225235301, statement: "301:52", relation: "pending_task_deliveries", where: "c.image->>'state' = 'suspended'", original: true},
	{version: 20261225235301, statement: "301:53", relation: "outbox", where: "r.kind = 'supervise' and r.payload->>'op' = 'suspend'"},
	{version: 20261225235301, statement: "301:54", relation: "outbox", where: "r.kind = 'supervise' and (r.payload ? 'exitWake')"},
	{version: 20261225235301, statement: "301:55", relation: "claims", where: "c.image->>'suspended_by' <> ''", original: true},
	{version: 20261225235301, statement: "301:56", relation: "claims", where: "(c.image->>'step_suspended')::boolean", original: true},

	{version: 20261225235303, statement: "303:23", relation: "claims", where: "(c.image->>'retired_at_write_mark')::bigint <> 0", original: true},
	{version: 20261225235303, statement: "303:23", relation: "pending_task_deliveries",
		where: "(c.image->>'retired_at_write_mark')::bigint <> 0", original: true},
	{version: 20261225235303, statement: "303:24", relation: "outbox",
		where: "r.kind = 'supervise' and r.payload->>'op' = 'start' and exists (select 1 from claims c where c.issue = r.issue and c.retired_at_write_mark <> 0)"},

	{version: 20261225235304, statement: "304:97", relation: "claims", where: "c.image->>'state' = 'retired'", original: true},
	{version: 20261225235304, statement: "304:98", relation: "claims", where: "c.image->>'state' = 'launch_uncertain'", original: true},
	{version: 20261225235304, statement: "304:98", relation: "pending_task_deliveries", where: "c.image->>'state' = 'launch_uncertain'", original: true},

	{version: 20261225235306, statement: "306:31-37", relation: "project_releases", where: "true"},
	{version: 20261225235306, statement: "306:35", relation: "claims_release_stopped_from_suspension", where: "true"},

	{version: 20261225235355, statement: "355:19", relation: "outbox",
		where: "r.kind = 'controller_notice' and r.payload->>'kind' = 'provider-errors'"},

	{version: 20261225235356, statement: "356:89", relation: "outbox", where: "r.kind = 'issue_release'"},
	{version: 20261225235356, statement: "356:90-92", relation: "outbox",
		where: "r.kind = 'issue_bundle' and not coalesce((r.payload->>'close')::boolean, false) and coalesce(jsonb_array_length(r.payload->'closeRoles'), 0) = 0"},
	{version: 20261225235356, statement: "356:94", relation: "issue_release_worker_sessions", where: "true"},
	{version: 20261225235356, statement: "356:95", relation: "pod_releases", where: "true"},
	{version: 20261225235356, statement: "356:96", relation: "issue_releases", where: "true"},
}

type conversionStep func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error

var capturesBefore = map[int]conversionStep{
	20261223231252: keepOutboxRows,
	20261225235258: keepOutboxRows,
	20261225235303: captureWriteMarkSequence,
}

var recordsAfter = map[int]conversionStep{
	20261223231252: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
		if err := keepRewrittenStarts(ctx, tx, c, version); err != nil {
			return err
		}
		return recordInsertedStarts(ctx, tx, c, version)
	},
	20261224031758: recordTaskPreparationArchive,
	20261225235258: recordInsertedStarts,
}

func preservationSteps() conversionSteps {
	steps := preservationStepsOf(rowCaptures)
	steps.repair = repairConversion
	steps.verify = verifyConversion
	return steps
}

func preservationStepsOf(captures []rowCapture) conversionSteps {
	return conversionSteps{
		before: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
			lossy := slices.IndexFunc(c.pending, func(m migrations.Migration) bool { return slices.Contains(migrations.LossyVersions, m.Version) })
			if lossy >= 0 && c.pending[lossy].Version == version {
				if err := captureOriginalRows(ctx, tx, c, captures); err != nil {
					return err
				}
			}
			for _, capture := range captures {
				if capture.original || capture.version != version {
					continue
				}
				if err := captureRows(ctx, tx, c, capture); err != nil {
					return err
				}
			}
			if step, ok := capturesBefore[version]; ok {
				return step(ctx, tx, c, version)
			}
			return nil
		},
		after: func(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
			if step, ok := recordsAfter[version]; ok {
				return step(ctx, tx, c, version)
			}
			return nil
		},
	}
}

func captureRows(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, capture rowCapture) error {
	var exists bool
	if err := tx.QueryRow(ctx, "select to_regclass($1) is not null", capture.relation).Scan(&exists); err != nil {
		return fmt.Errorf("find %s before %d: %w", capture.relation, capture.version, err)
	}
	if !exists {
		return nil
	}
	rows := capturedRowKeys[capture.relation] + ", to_jsonb(r) from " + capture.relation + " r"
	if capture.original {
		rows = claimImageRows[capture.relation]
	}
	_, err := tx.Exec(ctx, `insert into upgrade_captured_rows (conversion_id, version, statement, relation, row_key, row_image)
		select $1::uuid, $2::bigint, $3::text, $4::text, `+rows+` where `+capture.where,
		c.id, capture.version, capture.statement, capture.relation)
	if err != nil {
		return fmt.Errorf("capture the %s rows of %d's statement %s: %w", capture.relation, capture.version, capture.statement, err)
	}
	return nil
}

func captureOriginalRows(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, captures []rowCapture) error {
	due := slices.DeleteFunc(slices.Clone(captures), func(capture rowCapture) bool {
		return !capture.original || !slices.ContainsFunc(c.pending, func(m migrations.Migration) bool { return m.Version == capture.version })
	})
	if len(due) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `create temporary table upgrade_claim_images on commit drop as
		select r.token, `+claimImage+` as image from claims r`); err != nil {
		return fmt.Errorf("take each claim's image before the first pending lossy migration: %w", err)
	}
	for _, capture := range due {
		if err := captureRows(ctx, tx, c, capture); err != nil {
			return err
		}
	}
	return nil
}

func keepOutboxRows(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
	if _, err := tx.Exec(ctx, `create temporary table if not exists upgrade_outbox_before
		(version bigint not null, id bigint not null) on commit drop`); err != nil {
		return fmt.Errorf("make the outbox snapshot before %d: %w", version, err)
	}
	if _, err := tx.Exec(ctx, "insert into upgrade_outbox_before (version, id) select $1::bigint, id from outbox", version); err != nil {
		return fmt.Errorf("keep the outbox rows before %d: %w", version, err)
	}
	return nil
}

func recordInsertedStarts(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
	_, err := tx.Exec(ctx, `insert into upgrade_inserted_rows (conversion_id, version, relation, row_key)
		select $1::uuid, $2::bigint, 'outbox', o.id::text from outbox o
		where o.kind = 'supervise' and o.payload->>'op' = 'start'
		  and not exists (select 1 from upgrade_outbox_before b where b.version = $2::bigint and b.id = o.id)`, c.id, version)
	if err != nil {
		return fmt.Errorf("record the starts %d inserted: %w", version, err)
	}
	return nil
}

func keepRewrittenStarts(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
	_, err := tx.Exec(ctx, `delete from upgrade_captured_rows k
		where k.conversion_id = $1::uuid and k.version = $2::bigint and k.statement = '231252:485-512' and k.relation = 'outbox'
		  and exists (select 1 from outbox o where o.id::text = k.row_key and to_jsonb(o) = k.row_image)`, c.id, version)
	if err != nil {
		return fmt.Errorf("drop the captured starts %d left as they were: %w", version, err)
	}
	return nil
}

func captureWriteMarkSequence(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
	_, err := tx.Exec(ctx, `insert into upgrade_captured_values (conversion_id, version, name, value)
		select $1::uuid, $2::bigint, 'outbox_write_mark_seq', jsonb_build_object('last_value', last_value, 'is_called', is_called)
		from outbox_write_mark_seq`, c.id, version)
	if err != nil {
		return fmt.Errorf("capture outbox_write_mark_seq before %d: %w", version, err)
	}
	return nil
}

func recordTaskPreparationArchive(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
	if _, err := tx.Exec(ctx, `insert into upgrade_inserted_rows (conversion_id, version, relation, row_key)
		select $1::uuid, $2::bigint, 'task_branch_rows_removed', b.id::text from task_branch_rows_removed b`, c.id, version); err != nil {
		return fmt.Errorf("record the archive %d made: %w", version, err)
	}
	_, err := tx.Exec(ctx, `insert into upgrade_join_wait_tasks (conversion_id, issue, generation, task, archived_row)
		select distinct on (t.issue, t.generation, t.task) $1::uuid, t.issue, t.generation, t.task, b.id
		from task_branch_rows_removed b
		join plan_tasks t on t.issue = b.issue and t.task = b.payload->>'task'
		  and t.generation::text = b.payload->>'generation' and t.join_attempt::text = b.payload->>'attempt'
		join issues i on i.key = t.issue and i.generation = t.generation
		where t.state = 'running' and t.step_wait = 'join'
		order by t.issue, t.generation, t.task, b.id desc`, c.id)
	if err != nil {
		return fmt.Errorf("record the tasks whose saved start waited for a join before %d: %w", version, err)
	}
	return nil
}
