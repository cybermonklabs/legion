package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const startingDesignVersions = `coalesce(
	(select own.design_versions from task_agent_launches own
		where own.issue = l.issue and own.session = $1 and own.design_versions is not null
		order by own.design_versions_at desc limit 1),
	(select prior.design_versions from task_agent_launches prior
		where prior.issue = l.issue and prior.task_key = l.task_key and prior.team_run = l.team_run and prior.design_versions is not null
		order by prior.design_versions_at desc limit 1),
	(select coalesce(jsonb_object_agg(g.step, g.approved_version) filter (where g.approved_version is not null), '{}'::jsonb)
		from issues i left join design_gates g on g.issue = i.tree where i.key = l.issue group by i.key))`

func startLaunchDesign(ctx context.Context, tx pgx.Tx, saved SavedTaskLaunch, session string) error {
	tag, err := tx.Exec(ctx, `update task_agent_launches l set design_versions = `+startingDesignVersions+`, design_versions_at = clock_timestamp()
		where l.binding_id = $2::uuid and l.design_versions is null`, session, saved.BindingID)
	if err != nil {
		return fmt.Errorf("record the design versions launch %d of %s's %s starts from: %w", saved.Launch, saved.Issue, saved.Task, err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'design_changes', i.tree, '{}'::jsonb, 0, now(), ''
		from task_agent_launches l join issues i on i.key = l.issue
		where l.binding_id = $1::uuid and exists (select from design_gates g
			where g.issue = i.tree and g.approved_version > coalesce((l.design_versions->>g.step)::int, 0))`, saved.BindingID); err != nil {
		return fmt.Errorf("queue the design news of launch %d of %s's %s: %w", saved.Launch, saved.Issue, saved.Task, err)
	}
	return nil
}

// FillLaunchDesign gives each open launch of the project that has a session and no recorded design versions
// the versions that session starts from: a launch of an earlier release, or one that an import wrote.
func FillLaunchDesign(ctx context.Context, pool TxPool, project string) error {
	return TransactScoped(ctx, pool, "fill the design versions of open task launches", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select l.issue, l.task_key, l.launch, l.binding_id::text, l.session
			from task_agent_launches l join issues i on i.key = l.issue
			where i.project = $1 and l.ended_at is null and l.session <> '' and l.design_versions is null
			order by l.issue, l.task_key, l.launch`, project)
		if err != nil {
			return err
		}
		open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedTaskLaunch, error) {
			var l SavedTaskLaunch
			err := row.Scan(&l.Issue, &l.Task, &l.Launch, &l.BindingID, &l.Session)
			return l, err
		})
		if err != nil {
			return err
		}
		for _, launch := range open {
			if err := startLaunchDesign(ctx, tx, launch, launch.Session); err != nil {
				return err
			}
		}
		return nil
	})
}
