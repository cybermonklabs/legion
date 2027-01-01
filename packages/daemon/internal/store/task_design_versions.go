package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const startingDesignVersions = `coalesce(
	(select own.design_versions from task_agent_launches own
		where own.issue = $1 and own.session = l.session and own.binding_id <> l.binding_id
		  and own.design_versions <> '{}'::jsonb
		order by own.design_versions_at desc nulls last, own.binding_id limit 1),
	(select told.versions from design_news_told told
		where told.issue = $1 and told.audience = 'holder' and told.agent <> '' and told.session = l.session
		order by told.told_at desc, told.agent limit 1),
	case when $3::boolean or exists (select from task_agent_launches own
		where own.issue = $1 and own.session = l.session and own.binding_id <> l.binding_id)
		or exists (select from workflow_report_launches old where old.issue = $1 and old.session = l.session)
		or exists (select from step_starts old where old.issue = $1 and old.record->>'session' = l.session)
		then '{}'::jsonb end,
	(select coalesce(prior.design_versions, '{}'::jsonb) from task_agent_launches prior
		where prior.issue = $1 and prior.task_key = l.task_key and prior.team_run = l.team_run
		  and prior.binding_id <> l.binding_id
		order by coalesce(prior.design_versions_at, prior.ended_at) desc nulls last, prior.launch desc, prior.binding_id limit 1),
	(select jsonb_object_agg(g.step, g.approved_version) filter (where g.approved_version is not null)
		from issues i join design_gates g on g.issue = i.tree where i.key = $1),
	'{}'::jsonb)`

func startLaunchDesign(ctx context.Context, tx pgx.Tx, saved SavedTaskLaunch, existingSession bool) error {
	tag, err := tx.Exec(ctx, `update task_agent_launches l set design_versions = `+startingDesignVersions+`, design_versions_at = clock_timestamp()
		where l.issue = $1 and l.binding_id = $2::uuid and l.ended_at is null and l.session <> '' and l.design_versions is null`,
		saved.Issue, saved.BindingID, existingSession)
	if err != nil {
		return fmt.Errorf("record the design versions launch %d of %s's %s starts from: %w", saved.Launch, saved.Issue, saved.Task, err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'design_changes', i.tree, '{}'::jsonb, 0, now(), ''
		from task_agent_launches l join issues i on i.key = l.issue
		where l.issue = $1 and l.binding_id = $2::uuid and exists (select from design_gates g
			where g.issue = i.tree and g.approved_version > coalesce((l.design_versions->>g.step)::int, 0))`, saved.Issue, saved.BindingID); err != nil {
		return fmt.Errorf("queue the design news of launch %d of %s's %s: %w", saved.Launch, saved.Issue, saved.Task, err)
	}
	return nil
}

// FillLaunchDesign gives each open launch of the project that has a session and no recorded design versions
// the versions that session starts from: a launch of an earlier release, or one that an import wrote.
func FillLaunchDesign(ctx context.Context, pool TxPool, project string) error {
	return TransactScoped(ctx, pool, "fill the design versions of open task launches", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select l.issue, l.task_key, l.launch, l.binding_id::text
			from task_agent_launches l join issues i on i.key = l.issue
			where i.project = $1 and l.ended_at is null and l.session <> '' and l.design_versions is null
			order by l.issue, l.task_key, l.launch`, project)
		if err != nil {
			return err
		}
		open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedTaskLaunch, error) {
			var l SavedTaskLaunch
			err := row.Scan(&l.Issue, &l.Task, &l.Launch, &l.BindingID)
			return l, err
		})
		if err != nil {
			return err
		}
		for _, launch := range open {
			if err := startLaunchDesign(ctx, tx, launch, true); err != nil {
				return err
			}
		}
		return nil
	})
}
