package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const startingDesignVersions = `coalesce(
	(select prior.design_start_versions from task_agent_launches prior
		where prior.issue = $1 and prior.task_key = l.task_key and prior.attempt = l.attempt
		  and prior.team_run = l.team_run and prior.launch < l.launch and prior.design_start_versions is not null
		order by prior.launch limit 1),
	case when $3::boolean or exists (select from task_agent_launches own
		where own.issue = $1 and own.binding_id <> l.binding_id
		  and (own.session = l.session or (own.task_key = l.task_key and own.team_run = l.team_run)))
		or exists (select from workflow_report_launches old where old.issue = $1 and old.session = l.session)
		or exists (select from step_starts old where old.issue = $1 and old.record->>'session' = l.session)
		then '{}'::jsonb end,
	(select jsonb_object_agg(g.step || ':' || g.artifact_id, g.approved_version) filter (where g.approved_version is not null)
		from issues i join design_gates g on g.issue = i.tree where i.key = $1),
	'{}'::jsonb)`

const sessionDesignVersions = `(select own.design_versions from task_agent_launches own
	join issues member on member.key = own.issue
	join issues current on current.key = $1 and current.tree = member.tree
	where own.session = l.session and own.binding_id <> l.binding_id
	  and own.design_versions is not null
	order by own.design_versions_at desc nulls last, own.binding_id limit 1)`

func startLaunchDesign(ctx context.Context, tx pgx.Tx, issue, binding string, existingSession bool) error {
	tag, err := tx.Exec(ctx, `update task_agent_launches l
		set (design_versions, design_start_versions, design_versions_at) = (
			select coalesce(`+sessionDesignVersions+`, starting.versions), starting.versions, clock_timestamp()
			from (select `+startingDesignVersions+` as versions) starting
		)
		where l.issue = $1 and l.binding_id = $2::uuid and l.ended_at is null and l.session <> '' and l.design_versions is null`,
		issue, binding, existingSession)
	if err != nil {
		return fmt.Errorf("record the design versions of launch binding %s of %s: %w", binding, issue, err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'design_changes', i.tree, '{}'::jsonb, 0, now(), ''
		from task_agent_launches l join issues i on i.key = l.issue
		where l.issue = $1 and l.binding_id = $2::uuid and exists (select from design_gates g
			where g.issue = i.tree and g.approved_version > coalesce((l.design_versions->>(g.step || ':' || g.artifact_id))::int, 0))`, issue, binding); err != nil {
		return fmt.Errorf("queue the design news of launch binding %s of %s: %w", binding, issue, err)
	}
	return nil
}

// FillLaunchDesign records baselines for already running launches with no saved version.
func FillLaunchDesign(ctx context.Context, pool TxPool, project string) error {
	return TransactScoped(ctx, pool, "fill design versions of open task launches", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select l.issue, l.binding_id::text from task_agent_launches l
			join issues i on i.key = l.issue where i.project = $1 and l.ended_at is null and
			l.session <> '' and l.design_versions is null order by l.issue, l.task_key, l.launch`, project)
		if err != nil {
			return err
		}
		type binding struct{ issue, id string }
		open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (binding, error) {
			var value binding
			err := row.Scan(&value.issue, &value.id)
			return value, err
		})
		if err != nil {
			return err
		}
		for _, value := range open {
			if err := startLaunchDesign(ctx, tx, value.issue, value.id, true); err != nil {
				return err
			}
		}
		return nil
	})
}
