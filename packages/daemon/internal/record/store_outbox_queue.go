package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/noticelog"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Postgres) EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish GatedStepsPublish, nextAt time.Time) error {
	row, err := NewOutboxRow(publish.Project, publish, nextAt)
	if err != nil {
		return fmt.Errorf("enqueue the gated-steps publish of %s: %w", publish.Project, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')
		on conflict (issue) where kind = 'gated_steps_publish'
		do update set payload = excluded.payload where outbox.payload is distinct from excluded.payload`,
		string(row.Kind), row.Issue, string(row.Payload), row.NextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, err)
	}
	return nil
}

func (s *Postgres) EnqueueProjectController(ctx context.Context, tx pgx.Tx, project string, nextAt time.Time) error {
	if err := validateOutboxPayload(project, ProjectControllerPublish{}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, '{}'::jsonb, 0, $3, '')
		on conflict (issue) where kind = 'project_controller_publish'
		do update set next_at = least(outbox.next_at, excluded.next_at), lease_token = `+queueAgainLeaseSQL,
		string(OutboxKindProjectControllerPublish), project, nextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", OutboxKindProjectControllerPublish, project, err)
	}
	return nil
}

func (s *Postgres) EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publish DesignGatesPublish, nextAt time.Time) error {
	row, err := NewOutboxRow(publish.Issue, publish, nextAt)
	if err != nil {
		return fmt.Errorf("enqueue the design-gates publish of %s: %w", publish.Issue, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '')
		on conflict (issue) where kind = 'design_gates_publish'
		do update set payload = excluded.payload, lease_token = `+queueAgainLeaseSQL+`
		where outbox.payload is distinct from excluded.payload`,
		string(row.Kind), row.Issue, string(row.Payload), row.NextAt); err != nil {
		return fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, err)
	}
	return nil
}

func (s *Postgres) EnqueueBaseSettlements(ctx context.Context, tx pgx.Tx, project string, keys []string, nextAt time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select $1, i.key, '{}', 0, $4, '' from issues i where i.key = any($2::text[]) and i.project = $3
			and exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
				and (t.state = $5 or t.step_wait <> '')) order by i.key
		returning issue`, string(OutboxKindBaseSettlement), keys, project, nextAt, string(TaskPassed))
	if err != nil {
		return nil, fmt.Errorf("enqueue base settlement for affected issues of %s: %w", project, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("enqueue base settlement for affected issues of %s: %w", project, err)
	}
	return issues, nil
}

const outboxColumns = `id, kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until,
	coalesce(held_by_pause, 0) as held_by_pause, awaits_pod_since, state_seq, state_at, state_tx, first_publish, write_mark`

const (
	enqueueOutboxSQL = `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
		values ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, now()), $8, $9)`
	enqueueGatewayClassConflictSQL = `
		on conflict (issue, payload) where kind = 'gateway_class'
		do update set next_at = least(outbox.next_at, excluded.next_at), lease_token = ` + queueAgainLeaseSQL
)

func (s *Postgres) Enqueue(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	_, err := s.EnqueueID(ctx, tx, row)
	return err
}

func (s *Postgres) EnqueueID(ctx context.Context, tx pgx.Tx, row OutboxRow) (int64, error) {
	var createdAt *time.Time
	if !row.CreatedAt.IsZero() {
		createdAt = &row.CreatedAt
	}
	if !json.Valid(row.Payload) {
		return 0, fmt.Errorf("enqueue %s for %s: payload is not JSON", row.Kind, row.Issue)
	}
	if row.Kind == OutboxKindTaskBranch {
		if err := supersedeTaskBranchHeads(ctx, tx, row); err != nil {
			return 0, err
		}
	}
	statement := enqueueOutboxSQL
	if row.Kind == OutboxKindGatewayClass {
		statement += enqueueGatewayClassConflictSQL
	}
	var id int64
	if err := tx.QueryRow(ctx, statement+" returning id",
		string(row.Kind), row.Issue, string(row.Payload), row.Attempts, row.NextAt, row.LastError, createdAt, row.LeaseToken, row.LeaseUntil).Scan(&id); err != nil {
		return 0, fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, err)
	}
	noticelog.Queued(ctx, id, string(row.Kind), row.Issue, row.Payload)
	return id, nil
}

func supersedeTaskBranchHeads(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	if _, err := tx.Exec(ctx, `update outbox set payload = payload - 'heads'
		where kind = $1 and issue = $2 and payload->'task' = $3::jsonb->'task' and payload->'generation' = $3::jsonb->'generation'`,
		string(OutboxKindTaskBranch), row.Issue, string(row.Payload)); err != nil {
		return fmt.Errorf("enqueue %s for %s: take the kept heads off its task's older rows: %w", row.Kind, row.Issue, err)
	}
	return nil
}

const pendingPhaseStart = `issue = $1 and ` + phaseStartRow

const phaseStartRow = `kind = 'supervise'
	and payload->>'op' = 'start' and payload ? 'task' and payload ? 'phase'`

// boot's resume and the merger cutover repair), and the outbox tells the core a start was delivered only
func (s *Postgres) EnqueueStart(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	if !json.Valid(row.Payload) {
		return fmt.Errorf("enqueue the start of %s: payload is not JSON", row.Issue)
	}
	if _, err := tx.Exec(ctx, `with owed as (
			delete from outbox where id = (select id from outbox
				where `+pendingPhaseStart+`
					and coalesce(payload->>'needsSlot', 'false') = coalesce(($2::jsonb)->>'needsSlot', 'false')
					and (coalesce(payload->>'planTask', '') in ('', coalesce(($2::jsonb)->>'planTask', ''))
						or not exists (select from plan_tasks where plan_tasks.issue = $1
							and plan_tasks.generation = coalesce((($2::jsonb)->>'generation')::bigint, 0)
							and plan_tasks.task = outbox.payload->>'planTask'))
					and not coalesce(payload->>'phase' = ($2::jsonb)->>'phase'
						and payload->>'planTask' = ($2::jsonb)->>'planTask'
						and payload->>'role' <> ($2::jsonb)->>'role'
						and payload->>'role' = any($6::text[]) and ($2::jsonb)->>'role' = any($6::text[]), false)
					and (lease_until is null or lease_until <= $3)
				order by created_at, id limit 1)
				and (lease_until is null or lease_until <= $3)
			returning attempts, next_at, last_error, created_at, payload),
		stopped as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
			select 'supervise', $1,
					jsonb_build_object('op', 'start', 'tree', issues.tree, 'role', owed.payload->'role',
						'generation', case
							when owed.payload->>'role' = $9 and issues.key = issues.tree and issues.tree_generation <> 0
								then issues.tree_generation
							else issues.generation end,
						'ruleResume', true)
						|| case when owed.payload ? 'claim' then jsonb_build_object('claim', owed.payload->'claim') else '{}'::jsonb end,
					0, $3, '', '', null
			from owed join issues on issues.key = $1
			where (owed.payload->>'role', coalesce(owed.payload->>'claim', ''))
					is distinct from (($2::jsonb)->>'role', coalesce(($2::jsonb)->>'claim', ''))
				and exists (select 1 from claims where claims.issue = $1
					and claims.token = case when owed.payload ? 'claim' then owed.payload->>'claim'
						else 'legion-' || claims.project || '-' || lower(claims.issue) || '-' || (owed.payload->>'role') end
					and claims.state = $7 and claims.suspended_by = $8))
		insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
		select 'supervise', $1,
			case when owed.payload ? 'startAt' and not (($2::jsonb) ? 'startAt')
					and owed.payload->'generation' = ($2::jsonb)->'generation'
				then jsonb_set($2::jsonb, '{startAt}', owed.payload->'startAt')
				else $2::jsonb end
			|| case when owed.payload ? 'owedEffect' and not (($2::jsonb) ? 'owedEffect') and owed.payload ? 'entry'
					and owed.payload->'entry' = ($2::jsonb)->'entry'
					and owed.payload->'generation' = ($2::jsonb)->'generation'
					and owed.payload->'role' = ($2::jsonb)->'role'
					and owed.payload->'phase' is not distinct from ($2::jsonb)->'phase'
					and owed.payload->'planTask' is not distinct from ($2::jsonb)->'planTask'
				then jsonb_strip_nulls(jsonb_build_object('owedEffect', owed.payload->'owedEffect', 'obligation', owed.payload->'obligation',
					'obligationGeneration', owed.payload->'obligationGeneration'))
				else '{}'::jsonb end,
			coalesce(owed.attempts, $4), coalesce(owed.next_at, $3), coalesce(owed.last_error, $5),
			coalesce(owed.created_at, now()), '', null
		from (values (1)) as caller(one) left join owed on true`,
		row.Issue, string(row.Payload), row.NextAt, row.Attempts, row.LastError, joinRoles,
		string(supervise.StateSuspended), string(supervise.SuspendedByProjectRelease), string(claim.RoleArchitect)); err != nil {
		return fmt.Errorf("enqueue the start of %s: %w", row.Issue, err)
	}
	return nil
}

func (s *Postgres) StartPredatesRetirement(ctx context.Context, tx pgx.Tx, id int64, token claim.Token) (bool, error) {
	var stopped bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox o join claims c on c.token = $2
		where o.id = $1 and c.state = $3 and o.write_mark <= c.retired_at_write_mark
	)`, id, string(token), string(supervise.StateRetired)).Scan(&stopped)
	return stopped, err
}

func (s *Postgres) OwedStarts(ctx context.Context, tx pgx.Tx, project string) ([]OwedStart, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, string(owedStartsSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the starts %s owes its workers: %w", project, err)
	}
	defer rows.Close()
	var owed []OwedStart
	for rows.Next() {
		var start OwedStart
		if err := rows.Scan(&start.Issue, &start.CreatedAt, &start.ID, &start.WriteMark, &start.Role, &start.Phase,
			&start.Generation, &start.LeaseToken, &start.Claim, &start.Stands, &start.OwedEffect); err != nil {
			return nil, fmt.Errorf("list the starts %s owes its workers: %w", project, err)
		}
		owed = append(owed, start)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the starts %s owes its workers: %w", project, err)
	}
	return owed, nil
}

func (s *Postgres) DropStatusWrites(ctx context.Context, tx pgx.Tx, issue string) error {
	if _, err := tx.Exec(ctx, "delete from outbox where kind = $1 and issue = $2", string(OutboxKindDispatchStatus), issue); err != nil {
		return fmt.Errorf("drop the queued status writes of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) DropSetBacksOver(ctx context.Context, tx pgx.Tx, issue, status string) error {
	if _, err := tx.Exec(ctx, "delete from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3 and payload->>'observedStatus' = $4",
		string(OutboxKindDispatchStatus), issue, string(ReassertStatusRow), status); err != nil {
		return fmt.Errorf("drop the set-backs over %s of %s: %w", status, issue, err)
	}
	return nil
}

func (s *Postgres) DropOutboxRow(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error) {
	tag, err := tx.Exec(ctx, "delete from outbox where id = $1 and kind = $2 and issue = $3", row.ID, string(row.Kind), row.Issue)
	if err != nil {
		return false, fmt.Errorf("delete %s outbox row %d for %s: %w", row.Kind, row.ID, row.Issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) DropOutboxRows(ctx context.Context, tx pgx.Tx, rows []int64) error {
	if _, err := tx.Exec(ctx, "delete from outbox where id = any($1)", rows); err != nil {
		return fmt.Errorf("delete the outbox rows %v: %w", rows, err)
	}
	return nil
}

func (s *Postgres) DropUnfencedCheckWakes(ctx context.Context, tx pgx.Tx, check ProductionCheck) error {
	if _, err := tx.Exec(ctx, `delete from outbox where kind = $1 and issue = $2 and not payload ? 'wakeAt'
		and ((payload->>'openedAt')::timestamptz = $3 or
			(not payload ? 'openedAt' and $4 and $3 = (select max(opened_at) from production_checks where issue = $2)))`,
		string(OutboxKindCheckWake), check.Issue, check.OpenedAt, check.Generation == 0); err != nil {
		return fmt.Errorf("drop the queued unfenced wakes of %s's check opened at %s: %w", check.Issue, check.OpenedAt, err)
	}
	return nil
}

func (s *Postgres) NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (time.Time, bool, error) {
	if err := pg.TakeLock(ctx, tx, pg.KeyHookPromptsMessage, issue, string(role)); err != nil {
		return time.Time{}, false, fmt.Errorf("lock the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
	}
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where kind = $1 and issue = $2 and payload->'hook_prompts'->>'role' = $3
			and attempts = 0 and created_at > $5
			and next_at > $4 and (lease_until is null or lease_until <= $4)
		order by id limit 1 for update`,
		string(OutboxKindDispatchMessage), issue, string(role), now, now.Add(-window)))
	if errors.Is(err, pgx.ErrNoRows) {
		opened, err := NewOutboxRow(issue, UndeliveredHookPrompts{Role: role, Paragraphs: []string{paragraph}}.Message(issue), now.Add(window))
		if err != nil {
			return time.Time{}, false, fmt.Errorf("open the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
		}
		opened.CreatedAt = now
		if err := s.Enqueue(ctx, tx, opened); err != nil {
			return time.Time{}, false, err
		}
		return opened.NextAt, true, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
	}
	payload, err := DecodeOutboxPayload(row)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the message of %s's undelivered hook prompts on %s: %w", role, issue, err)
	}
	prompts := *payload.(MessagePost).HookPrompts
	prompts.Paragraphs = append(prompts.Paragraphs, paragraph)
	joined, err := NewOutboxRow(issue, prompts.Message(issue), row.NextAt)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("name a prompt in the message of %s's undelivered hook prompts on %s, outbox row %d: %w", role, issue, row.ID, err)
	}
	if _, err := tx.Exec(ctx, `update outbox set payload = $2 where id = $1`, row.ID, string(joined.Payload)); err != nil {
		return time.Time{}, false, fmt.Errorf("name a prompt in the message of %s's undelivered hook prompts on %s, outbox row %d: %w", role, issue, row.ID, err)
	}
	return row.NextAt, false, nil
}
